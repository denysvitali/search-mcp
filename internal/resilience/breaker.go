package resilience

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/denysvitali/search-mcp/internal/search"
)

// ErrCircuitOpen is returned (wrapped) when the breaker is open and rejects a
// call without invoking the inner provider.
var ErrCircuitOpen = errors.New("circuit breaker open")

type breakerState int

const (
	stateClosed breakerState = iota
	stateOpen
	stateHalfOpen
)

// BreakerOptions configures CircuitBreaker.
type BreakerOptions struct {
	// Threshold is the number of consecutive failures that trips the breaker
	// from closed to open. Values < 1 are clamped to 1.
	Threshold int

	// Cooldown is how long the breaker stays open before allowing a half-open
	// trial call. Values <= 0 are clamped to a small default.
	Cooldown time.Duration

	// now, if set, replaces time.Now for testing.
	now func() time.Time
}

// CircuitBreaker is a per-instance circuit breaker around an inner provider.
//
// Closed: calls pass through; N consecutive failures open the breaker.
// Open: calls fast-fail with ErrCircuitOpen until Cooldown elapses.
// Half-open: a single trial call is allowed; success closes the breaker,
// failure re-opens it.
type CircuitBreaker struct {
	inner search.Provider
	opts  BreakerOptions

	mu           sync.Mutex
	generation   uint64
	state        breakerState
	failures     int
	retryAt      time.Time
	halfOpenBusy bool // a half-open trial is in flight
	// lastErr is the most recent failure, retained so provider_status can report
	// why a provider is degraded rather than only that it is.
	lastErr error
}

// NewCircuitBreaker wraps inner with circuit-breaking behaviour.
func NewCircuitBreaker(inner search.Provider, opts BreakerOptions) *CircuitBreaker {
	if opts.Threshold < 1 {
		opts.Threshold = 1
	}
	if opts.Cooldown <= 0 {
		opts.Cooldown = 30 * time.Second
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	breaker := &CircuitBreaker{
		inner: inner,
		opts:  opts,
		state: stateClosed,
	}
	recordBreakerState(inner.Name(), "closed")
	return breaker
}

// Name delegates to the inner provider.
func (c *CircuitBreaker) Name() string { return c.inner.Name() }

// Search proxies to the inner provider, applying circuit-breaker logic.
func (c *CircuitBreaker) Search(ctx context.Context, req search.Request) (search.Response, error) {
	return c.SearchLimited(ctx, req, nil)
}

func (c *CircuitBreaker) SearchLimited(ctx context.Context, req search.Request, wait func(context.Context) error) (search.Response, error) {
	if err := ctx.Err(); err != nil {
		return search.Response{}, err
	}
	generation, err := c.beforeCall()
	if err != nil {
		return search.Response{}, err
	}

	if wait != nil {
		if err := wait(ctx); err != nil {
			// Local throttling says nothing about provider health.
			c.afterCall(generation, err, true)
			return search.Response{}, err
		}
	}
	resp, err := c.inner.Search(ctx, req)
	c.afterCall(generation, err, errors.Is(ctx.Err(), context.Canceled))
	if err != nil {
		return search.Response{}, err
	}
	return resp, nil
}

// beforeCall checks the breaker state and decides whether the call may proceed.
func (c *CircuitBreaker) beforeCall() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch c.state {
	case stateOpen:
		if !c.opts.now().Before(c.retryAt) {
			// Transition to half-open and let this single call be the trial.
			c.state = stateHalfOpen
			c.generation++
			c.halfOpenBusy = true
			recordBreakerTransition(c.inner.Name(), "half-open")
			return c.generation, nil
		}
		return c.generation, fmt.Errorf("%s: %w", c.inner.Name(), ErrCircuitOpen)
	case stateHalfOpen:
		// Only one trial call is permitted while half-open.
		if c.halfOpenBusy {
			return c.generation, fmt.Errorf("%s: %w", c.inner.Name(), ErrCircuitOpen)
		}
		c.halfOpenBusy = true
		return c.generation, nil
	default: // stateClosed
		return c.generation, nil
	}
}

// afterCall records the outcome and updates the breaker state.
func (c *CircuitBreaker) afterCall(generation uint64, err error, canceled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Calls admitted before an open/half-open transition cannot change the
	// current trial's state. Caller cancellation is not evidence of failure.
	if generation != c.generation {
		return
	}
	if canceled {
		if c.state == stateHalfOpen {
			c.halfOpenBusy = false
		}
		return
	}

	if c.state == stateHalfOpen {
		c.halfOpenBusy = false
	}

	if err == nil {
		// Success closes the breaker and resets the failure count.
		if c.state != stateClosed {
			c.generation++
			recordBreakerTransition(c.inner.Name(), "closed")
		}
		c.state = stateClosed
		c.failures = 0
		c.lastErr = nil
		return
	}
	c.lastErr = err

	var limited *search.RateLimitedError
	cooldown := c.opts.Cooldown
	hasHint := errors.As(err, &limited) && limited.RetryAfter > 0
	if hasHint {
		// Bound untrusted headers so an invalid date cannot disable a backend indefinitely.
		cooldown = max(cooldown, min(limited.RetryAfter, 24*time.Hour))
	}
	if c.state == stateClosed {
		c.failures++
		// Explicit challenges and retry hints warrant a pause immediately.
		if !errors.Is(err, search.ErrBlocked) && !hasHint && c.failures < c.opts.Threshold {
			return
		}
	}
	c.state = stateOpen
	c.generation++
	c.retryAt = c.opts.now().Add(cooldown)
	recordBreakerTransition(c.inner.Name(), "open")
}
