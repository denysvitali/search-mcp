package search

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/time/rate"
)

type Service struct {
	// providers maps a provider name to its implementation.
	providers map[string]Provider
	// limiters holds one rate limiter per provider name.
	limiters map[string]*rate.Limiter
	// logger is used for diagnostics and non-fatal warnings.
	logger logrus.FieldLogger
	// tracer creates spans for search operations.
	tracer trace.Tracer
	// requests counts search requests, labelled by provider and status. May be nil if instrument creation failed.
	requests metric.Int64Counter
	// latency records search request durations in milliseconds. May be nil if instrument creation failed.
	latency metric.Float64Histogram
	// providerTimeout bounds one provider attempt, including its rate-limit wait.
	// A zero value disables the per-provider deadline.
	providerTimeout time.Duration
	reserves        []string
}

// ServiceOptions configures a Service without forcing callers to grow the
// positional NewService constructor every time a reliability knob is added.
type ServiceOptions struct {
	// Reserves run in order only after the regular providers have no usable hits.
	Reserves          []string
	RequestsPerSecond float64
	Burst             int
	ProviderTimeout   time.Duration
	Logger            logrus.FieldLogger
}

func NewService(providers []Provider, requestsPerSecond float64, burst int, logger logrus.FieldLogger) (*Service, error) {
	return NewServiceWithOptions(providers, ServiceOptions{
		RequestsPerSecond: requestsPerSecond,
		Burst:             burst,
		Logger:            logger,
	})
}

// NewServiceWithOptions constructs a search service with explicit operational
// limits. ProviderTimeout is deliberately separate from the HTTP client's
// timeout: it also bounds rate-limit waits and gives fan-out a predictable
// maximum latency per backend.
func NewServiceWithOptions(providers []Provider, opts ServiceOptions) (*Service, error) {
	if len(providers) == 0 {
		return nil, errors.New("at least one provider is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = logrus.New()
	}
	requestsPerSecond := opts.RequestsPerSecond
	burst := opts.Burst
	if requestsPerSecond <= 0 {
		requestsPerSecond = 1
	}
	if burst <= 0 {
		burst = 1
	}

	meter := otel.Meter("search-mcp/search")
	requests, err := meter.Int64Counter("search_requests_total")
	if err != nil {
		logger.WithError(err).Warn("failed to create search_requests_total counter; request metrics disabled")
		requests = nil
	}
	latency, err := meter.Float64Histogram("search_request_duration_ms")
	if err != nil {
		logger.WithError(err).Warn("failed to create search_request_duration_ms histogram; latency metrics disabled")
		latency = nil
	}

	s := &Service{
		reserves:        slices.Clone(opts.Reserves),
		providers:       make(map[string]Provider, len(providers)),
		limiters:        make(map[string]*rate.Limiter, len(providers)),
		logger:          logger,
		tracer:          otel.Tracer("search-mcp/search"),
		requests:        requests,
		latency:         latency,
		providerTimeout: opts.ProviderTimeout,
	}

	for _, provider := range providers {
		name := provider.Name()
		s.providers[name] = provider
		s.limiters[name] = rate.NewLimiter(rate.Limit(requestsPerSecond), burst)
	}

	for i, name := range s.reserves {
		if s.providers[name] == nil || slices.Contains(s.reserves[:i], name) {
			return nil, fmt.Errorf("invalid reserve provider %q", name)
		}
	}
	return s, nil
}

func (s *Service) primaryNames() []string {
	return slices.DeleteFunc(s.ProviderNames(), func(name string) bool { return slices.Contains(s.reserves, name) })
}

func (s *Service) ProviderNames() []string {
	names := make([]string, 0, len(s.providers))
	for name := range s.providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Provider returns the configured provider by name, or nil when unknown.
// Callers use it to inspect decorator state (e.g. circuit breakers).
func (s *Service) Provider(name string) Provider {
	return s.providers[name]
}

// RateLimitTokens reports the current token count of the provider's rate
// limiter. Fractional tokens are possible; values below 1 mean the next call
// will wait.
func (s *Service) RateLimitTokens(name string) (float64, bool) {
	limiter, ok := s.limiters[name]
	if !ok {
		return 0, false
	}
	return limiter.Tokens(), true
}

func (s *Service) Search(ctx context.Context, req Request) (Response, error) {
	ctx, span := s.tracer.Start(ctx, "search")
	defer span.End()

	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		return Response{}, errors.New("query is required")
	}
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	if req.Count < 0 || req.MaxPerHost < 0 {
		return Response{}, errors.New("count and max_per_host must not be negative")
	}
	if req.Count == 0 {
		req.Count = 10
	}
	req.Count = min(req.Count, MaxResultCount)
	var err error
	if req.IncludeDomains, err = normalizeDomains(req.IncludeDomains); err != nil {
		return Response{}, err
	}
	if req.ExcludeDomains, err = normalizeDomains(req.ExcludeDomains); err != nil {
		return Response{}, err
	}
	if req.Provider == "" {
		// With no provider requested, fan out to every configured provider and
		// merge the rankings. Each public backend fails independently and often
		// (anti-bot challenges, transport blips), so querying all of them is what
		// keeps a search useful when any single one is unavailable.
		if len(s.providers) == 0 {
			return Response{}, errors.New("no providers configured")
		}
		req.Provider = AllProviders
	}

	if req.Provider == AllProviders {
		return s.searchAll(ctx, span, req)
	}

	primary := req.Provider
	if _, ok := s.providers[primary]; !ok {
		return Response{}, fmt.Errorf("unknown provider %q", primary)
	}

	span.SetAttributes(
		attribute.String("search.provider.requested", primary),
		attribute.Int("search.count", req.Count),
	)

	// Build the deterministic attempt order: the primary provider first, then the
	// remaining providers sorted by name. Any failure or empty selection falls
	// through to the next provider.
	order := []string{primary}
	for _, name := range append(s.primaryNames(), s.reserves...) {
		if name != primary {
			order = append(order, name)
		}
	}
	var errs []error
	var emptyResp *Response
	hadError := false
	var degraded []ProviderFailure
	for i, name := range order {
		// Respect context cancellation/deadlines before each attempt; do not fall
		// back when the caller has already given up.
		if err := ctx.Err(); err != nil {
			return Response{}, err
		}

		attempt := req
		attempt.Provider = name
		resp, err := s.searchOne(ctx, span, attempt)
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		if err == nil {
			resp.Results = selectResults(resp.Results, req)
		}
		if err == nil && len(resp.Results) == 0 {
			// Public HTML providers sometimes answer bot mitigation with a
			// syntactically valid page that contains no result nodes. An empty
			// result is also legitimate, so retain it and try the remaining
			// providers for recall rather than turning it into an error.
			resp.Provider = name
			emptyResp = &resp
			s.logger.WithField("provider", name).Debug("provider returned no results; trying next provider")
			continue
		}
		if err == nil {
			if i > 0 {
				// We only reach here past the primary when a fallback succeeded.
				span.SetAttributes(
					attribute.Bool("search.fallback", true),
					attribute.String("search.fallback.served_by", name),
				)
				span.AddEvent("search.fallback", trace.WithAttributes(
					attribute.String("search.fallback.from", primary),
					attribute.String("search.fallback.to", name),
				))
			}
			resp.Provider = name
			resp.Degraded = append(degraded, resp.Degraded...)
			return resp, nil
		}

		errs = append(errs, fmt.Errorf("%s: %w", name, err))
		hadError = true
		degraded = append(degraded, ProviderFailure{Provider: name, Error: err.Error()})

		// The caller's context is the only thing that stops the chain. Surface
		// its own error so the real cancellation/deadline reason is not masked
		// by the provider error the cancellation triggered.
		//
		// Everything else falls through to the next provider. Note that the
		// error alone cannot decide this: a provider's own HTTP client timeout
		// wraps context.DeadlineExceeded too, and that is a per-provider fault
		// the next provider may well not share.
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}

		s.logger.WithError(err).WithFields(logrus.Fields{
			"provider": name,
		}).Warn("provider failed; trying next provider")
	}
	if emptyResp != nil && !hadError {
		return *emptyResp, nil
	}

	if len(errs) == 0 {
		return Response{}, errors.New("all providers failed: no providers attempted")
	}
	return Response{}, joinProviderErrors(errs)
}

// joinProviderErrors wraps every provider failure into a single error so the
// caller sees each provider's own reason instead of only whichever attempt
// happened to run last.
func joinProviderErrors(errs []error) error {
	return fmt.Errorf("all providers failed: %w", errors.Join(errs...))
}

// searchOne applies the provider's rate limiter and performs a single provider
// search, recording per-attempt metrics and tracing. req.Provider selects the
// provider and must already be validated by the caller.
func (s *Service) searchOne(ctx context.Context, span trace.Span, req Request) (Response, error) {
	provider := s.providers[req.Provider]
	if s.providerTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.providerTimeout)
		defer cancel()
	}

	attrs := []attribute.KeyValue{
		attribute.String("search.provider", req.Provider),
		attribute.Int("search.count", req.Count),
	}

	start := time.Now()
	attempt := req
	attempt.Count = candidateCount(req)
	// These options operate on merged results, never on provider/cache state.
	attempt.IncludeDomains = nil
	attempt.ExcludeDomains = nil
	attempt.MaxPerHost = 0
	rateLimited := false
	resp, err := SearchLimited(ctx, provider, attempt, func(ctx context.Context) error {
		err := s.limiters[req.Provider].Wait(ctx)
		rateLimited = err != nil
		return err
	})
	if err == nil {
		resp.Query = req.Query
		resp.Provider = req.Provider
		resp.Results = fuseResults([]Response{resp}, attempt.Count)
	}
	status := "ok"
	if rateLimited {
		status = "rate_limited"
	} else if err != nil {
		status = "error"
		span.RecordError(err)
	}

	s.countRequest(ctx, req.Provider, status)
	if s.latency != nil {
		s.latency.Record(ctx, float64(time.Since(start).Milliseconds()), metric.WithAttributes(attrs...))
	}
	return resp, err
}

// countRequest increments the request counter if it is available.
func (s *Service) countRequest(ctx context.Context, provider, status string) {
	if s.requests == nil {
		return
	}
	s.requests.Add(ctx, 1, metric.WithAttributes(
		attribute.String("search.provider", provider),
		attribute.String("search.status", status),
	))
}
