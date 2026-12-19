package search

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// AllProviders is the reserved provider name that fans a query out to the
// primary providers concurrently and merges the results.
const AllProviders = "all"

// rrfK is the reciprocal-rank-fusion constant; 60 is the standard value from
// the original RRF paper and keeps single-provider top hits from dominating.
const rrfK = 60

// searchAll queries every provider in parallel and merges their result lists
// with reciprocal rank fusion, deduplicating by normalized URL. Providers
// that fail are skipped; the call only errors when every provider fails.
func (s *Service) searchAll(ctx context.Context, span trace.Span, req Request) (Response, error) {
	names := s.ProviderNames()
	if i := slices.Index(names, s.reserve); i >= 0 {
		names = slices.Delete(names, i, i+1)
	}
	span.SetAttributes(attribute.Bool("search.fanout", true))

	type outcome struct {
		name string
		resp Response
		err  error
	}
	outcomes := make([]outcome, len(names))

	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			attempt := req
			attempt.Provider = name
			resp, err := s.searchOne(ctx, span, attempt)
			outcomes[i] = outcome{name: name, resp: resp, err: err}
		})
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return Response{}, err
	}

	var responses []Response
	var errs []error
	var degraded []ProviderFailure
	collect := func(o outcome) {
		if o.err != nil {
			s.logger.WithError(o.err).WithField("provider", o.name).Warn("provider failed during fan-out")
			errs = append(errs, fmt.Errorf("%s: %w", o.name, o.err))
			degraded = append(degraded, ProviderFailure{Provider: o.name, Error: o.err.Error()})
			return
		}
		responses = append(responses, o.resp)
	}
	for _, o := range outcomes {
		collect(o)
	}
	var merged []Result
	if len(responses) == 1 {
		// searchOne already normalized and deduplicated this ranking.
		merged = selectResults(responses[0].Results, req)
	} else {
		merged = selectResults(fuseResults(responses, 0), req)
	}
	if len(merged) == 0 && s.reserve != "" {
		attempt := req
		attempt.Provider = s.reserve
		resp, err := s.searchOne(ctx, span, attempt)
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		collect(outcome{name: s.reserve, resp: resp, err: err})
		if err == nil {
			merged = selectResults(resp.Results, req)
		}
	}
	if len(responses) == 0 {
		return Response{}, joinProviderErrors(errs)
	}
	if len(degraded) > 0 {
		span.SetAttributes(attribute.Int("search.fanout.degraded", len(degraded)))
	}

	return Response{Query: req.Query, Provider: AllProviders, Results: merged, Degraded: degraded}, nil
}

// fuseResults merges per-provider rankings with reciprocal rank fusion:
// score(doc) = Σ 1/(rrfK + rank). The first occurrence of a URL supplies the
// displayed URL; missing metadata is filled from subsequent occurrences.
// Each provider contributes at most one vote per document.
func fuseResults(responses []Response, count int) []Result {
	type fused struct {
		result  Result
		score   float64
		sources []string
	}
	byURL := make(map[string]*fused)
	var order []string

	for _, resp := range responses {
		seen := make(map[string]bool)
		rank := 0
		for _, result := range resp.Results {
			result.Title = strings.TrimSpace(result.Title)
			result.URL = strings.TrimSpace(result.URL)
			if result.URL == "" {
				// A malformed row should not consume a rank or leak an unusable
				// result into the merged response.
				continue
			}
			parsed, err := url.Parse(result.URL)
			if err != nil || parsed.Hostname() == "" || parsed.User != nil || (strings.ToLower(parsed.Scheme) != "http" && strings.ToLower(parsed.Scheme) != "https") {
				// Provider APIs occasionally leak an internal relative link or a
				// malformed redirect. Keep the merged contract absolute and safe.
				continue
			}
			if result.Title == "" {
				// Keep a usable schema-valid row when a provider omits its title.
				// The URL is a better fallback than silently dropping an otherwise
				// valuable hit.
				result.Title = result.URL
			}
			key := normalizedURL(parsed)
			if result.Source == "" {
				result.Source = resp.Provider
			}
			result.Description = strings.Join(strings.Fields(result.Description), " ")
			entry, ok := byURL[key]
			if !ok {
				entry = &fused{result: result}
				byURL[key] = entry
				order = append(order, key)
			} else {
				if entry.result.Title == entry.result.URL && result.Title != result.URL {
					entry.result.Title = result.Title
				}
				if len(result.Description) > len(entry.result.Description) {
					entry.result.Description = result.Description
				}
				if entry.result.Published == "" {
					entry.result.Published = result.Published
				}
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			rank++
			entry.score += 1.0 / float64(rrfK+rank)
			if result.Source != "" && !slices.Contains(entry.sources, result.Source) {
				entry.sources = append(entry.sources, result.Source)
			}
		}
	}

	sort.SliceStable(order, func(i, j int) bool {
		return byURL[order[i]].score > byURL[order[j]].score
	})

	results := make([]Result, 0, len(order))
	for _, key := range order {
		if count > 0 && len(results) >= count {
			break
		}
		entry := byURL[key]
		entry.result.Source = strings.Join(entry.sources, ",")
		results = append(results, entry.result)
	}
	return results
}

// NormalizeResultURL folds trivial URL variations and common analytics
// parameters so the same document from multiple providers deduplicates.
// Tracking parameters are intentionally limited to well-known analytics keys;
// arbitrary query parameters can be part of the document identity.
func NormalizeResultURL(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return strings.ToLower(raw)
	}
	return normalizedURL(u)
}

func normalizedURL(u *url.URL) string {
	u.Scheme = "https"
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u.Host = host
	u.Fragment = ""
	// Trim only literal slashes. A percent-encoded slash can be part of a
	// document identifier and must not be decoded into a path separator.
	u.RawPath = strings.TrimRight(u.EscapedPath(), "/")
	u.Path, _ = url.PathUnescape(u.RawPath)
	query := u.Query()
	for key := range query {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "utm_") || slices.Contains([]string{
			"gclid", "dclid", "fbclid", "msclkid", "mc_cid", "mc_eid",
		}, lower) {
			query.Del(key)
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// normalizeResultURL keeps the package-private name used by older tests and
// callers inside this package.
func normalizeResultURL(raw string) string { return NormalizeResultURL(raw) }
