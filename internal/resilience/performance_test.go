package resilience

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/denysvitali/search-mcp/internal/search"
)

func BenchmarkCachedSearch(b *testing.B) {
	p := NewCachingProvider(&stubProvider{resp: search.Response{Results: []search.Result{{URL: "https://example.org"}}}}, CacheOptions{TTL: time.Minute})
	svc, err := search.NewService([]search.Provider{p}, 100, 1, nil)
	if err != nil {
		b.Fatal(err)
	}
	req := search.Request{Query: "example"}
	if _, err := svc.Search(b.Context(), req); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := svc.Search(b.Context(), req); err != nil {
			b.Fatal(err)
		}
	}
}

func TestConcurrentMissUsesOneToken(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	inner := &stubProvider{fn: func(n int, _ context.Context, _ search.Request) (search.Response, error) {
		if n == 1 {
			close(started)
		}
		<-release
		return search.Response{Results: []search.Result{{URL: "https://example.org"}}}, nil
	}}
	svc, err := search.NewService([]search.Provider{Wrap(inner, Config{CacheTTL: time.Minute})}, 0.001, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	errs := make(chan error, 32)
	for range cap(errs) {
		go func() {
			_, err := svc.Search(ctx, search.Request{Query: "test"})
			errs <- err
		}()
	}
	<-started
	close(release)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls != 1 {
		t.Fatalf("got %d calls", inner.calls)
	}
}

func TestOpenCircuitSkipsLimiter(t *testing.T) {
	p := Wrap(&stubProvider{errs: []error{search.ErrBlocked}}, Config{BreakerThreshold: 1, BreakerCooldown: time.Minute})
	svc, err := search.NewService([]search.Provider{p}, 0.001, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, want := range []error{search.ErrBlocked, ErrCircuitOpen} {
		if _, err := svc.Search(ctx, search.Request{Query: "test"}); !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	}
}
