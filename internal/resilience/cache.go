package resilience

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/denysvitali/search-mcp/internal/search"
)

// defaultCacheMaxEntries bounds the in-memory cache so a pathological caller
// cannot grow it without limit. When exceeded, expired entries are swept and,
// if still over budget, the whole map is reset.
const defaultCacheMaxEntries = 1024

// CacheOptions configures CachingProvider.
type CacheOptions struct {
	// TTL is how long a successful response stays valid. A zero or negative TTL
	// disables caching (pass-through).
	TTL time.Duration

	// MaxEntries bounds the cache size. Values <= 0 use a default.
	MaxEntries int

	// now, if set, replaces time.Now for testing.
	now func() time.Time
}

type cacheEntry struct {
	resp      search.Response
	expiresAt time.Time
}

type pendingCall struct {
	done chan struct{}
	err  error
}

// CachingProvider is an in-memory TTL cache around an inner provider. Only
// successful responses are cached; errors are always propagated.
type CachingProvider struct {
	inner search.Provider
	opts  CacheOptions

	mu      sync.Mutex
	entries map[string]cacheEntry
	pending map[string]*pendingCall
}

// NewCachingProvider wraps inner with a TTL cache. A non-positive TTL yields a
// transparent pass-through.
func NewCachingProvider(inner search.Provider, opts CacheOptions) *CachingProvider {
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = defaultCacheMaxEntries
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	return &CachingProvider{
		inner:   inner,
		opts:    opts,
		entries: make(map[string]cacheEntry),
		pending: make(map[string]*pendingCall),
	}
}

// Name delegates to the inner provider.
func (p *CachingProvider) Name() string { return p.inner.Name() }

// Search returns a cached response when fresh, otherwise calls the inner
// provider and caches a successful result.
func (p *CachingProvider) Search(ctx context.Context, req search.Request) (search.Response, error) {
	return p.SearchLimited(ctx, req, nil)
}

// SearchLimited reserves a token only for upstream work. Concurrent misses
// wait for the owner to populate the cache, retaining their own deadlines.
func (p *CachingProvider) SearchLimited(ctx context.Context, req search.Request, wait func(context.Context) error) (search.Response, error) {
	if err := ctx.Err(); err != nil {
		return search.Response{}, err
	}
	if p.opts.TTL <= 0 {
		return search.SearchLimited(ctx, p.inner, req, wait)
	}
	key := cacheKey(req)
	for {
		if err := ctx.Err(); err != nil {
			return search.Response{}, err
		}
		p.mu.Lock()
		if resp, ok := p.getLocked(key); ok {
			p.mu.Unlock()
			recordCacheEvent(ctx, p.Name(), "hit")
			return resp, nil
		}
		call := p.pending[key]
		if call == nil {
			call = &pendingCall{done: make(chan struct{})}
			p.pending[key] = call
			p.mu.Unlock()
			recordCacheEvent(ctx, p.Name(), "miss")
			resp, err := search.SearchLimited(ctx, p.inner, req, wait)
			if err == nil {
				p.set(key, resp)
			}
			p.mu.Lock()
			// A canceled owner should not fail other callers with time left.
			if ctx.Err() == nil {
				call.err = err
			}
			delete(p.pending, key)
			close(call.done)
			p.mu.Unlock()
			return resp, err
		}
		p.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil && ctx.Err() == nil {
				return search.Response{}, call.err
			}
		case <-ctx.Done():
			return search.Response{}, ctx.Err()
		}
	}
}

// getLocked returns a non-expired cached response, applying lazy expiry.
func (p *CachingProvider) getLocked(key string) (search.Response, bool) {
	entry, ok := p.entries[key]
	if !ok {
		return search.Response{}, false
	}
	if !p.opts.now().Before(entry.expiresAt) {
		delete(p.entries, key)
		return search.Response{}, false
	}
	return cloneResponse(entry.resp), true
}

// set stores resp under key, enforcing the size guard.
func (p *CachingProvider) set(key string, resp search.Response) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.entries) >= p.opts.MaxEntries {
		p.evictExpiredLocked()
		if len(p.entries) >= p.opts.MaxEntries {
			// Still over budget after sweeping expired entries: reset to keep
			// memory bounded. Simpler and adequate for a SERP cache.
			p.entries = make(map[string]cacheEntry)
		}
	}
	p.entries[key] = cacheEntry{
		resp:      cloneResponse(resp),
		expiresAt: p.opts.now().Add(p.opts.TTL),
	}
}

// evictExpiredLocked removes expired entries. Caller must hold p.mu.
func (p *CachingProvider) evictExpiredLocked() {
	now := p.opts.now()
	for k, e := range p.entries {
		if !now.Before(e.expiresAt) {
			delete(p.entries, k)
		}
	}
}

// cloneResponse prevents caller normalization/mutation from changing cached
// results, including concurrent requests sharing one cache entry.
func cloneResponse(resp search.Response) search.Response {
	resp.Results = slices.Clone(resp.Results)
	resp.Degraded = slices.Clone(resp.Degraded)
	return resp
}

// cacheKey includes headers because they can change authorization, language,
// and upstream behavior. JSON keeps field boundaries unambiguous and sorts maps.
func cacheKey(req search.Request) string {
	key, _ := json.Marshal(struct {
		Query                                              string
		Count                                              int
		Country, Language, SafeSearch, Freshness, Provider string
		Headers                                            map[string]string
	}{req.Query, req.Count, req.Country, req.Language, req.SafeSearch, req.Freshness, req.Provider, req.ExtraHeaders})
	return string(key)
}
