package secrets

import (
	"context"
	"errors"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	mintAttemptsPerCall = 3
	mintWaitBudget      = 10 * time.Second
	mintAttemptTimeout  = 5 * time.Second
	rateLimitedWait     = time.Minute
	retryBudgetSize     = 60
	retryBudgetRefill   = time.Second
)

var backoffCeilings = [mintAttemptsPerCall - 1]time.Duration{2 * time.Second, 4 * time.Second}

const (
	attemptOK          = "ok"
	attemptUpstream    = "upstream"
	attemptRateLimited = "rate_limited"
	attemptRefused     = "refused"
	attemptCancelled   = "cancelled"
)

type Retry struct {
	Now      func() time.Time
	Sleep    func(ctx context.Context, wait time.Duration) error
	Draw     func(ceiling time.Duration) time.Duration
	attempts *metrics.Counter

	once   sync.Once
	budget *rate.Limiter
}

func NewRetry(r *metrics.Registry) *Retry {
	return &Retry{attempts: r.NewCounter("broker_mint_attempts_total",
		"Attempts of the calls the minters make upstream, by the secret's type, the outcome (ok, upstream, rate_limited, refused, cancelled) and the attempt's number (1 to 3).")}
}

func MintAttempts(err error) int {
	var attempts *attemptsError
	if errors.As(err, &attempts) {
		return attempts.attempts
	}
	return 0
}

type attemptsError struct {
	err      error
	attempts int
}

func (e *attemptsError) Error() string { return e.err.Error() }

func (e *attemptsError) Unwrap() error { return e.err }

func withAttempts(err, call error) error {
	if attempts := MintAttempts(call); attempts > 0 {
		return &attemptsError{err: err, attempts: attempts}
	}
	return err
}

func (r *Retry) now() time.Time {
	if r == nil || r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Retry) sleep(ctx context.Context, wait time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, wait)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Retry) draw(ceiling time.Duration) time.Duration {
	if ceiling <= 0 {
		return 0
	}
	if r.Draw == nil {
		return rand.N(ceiling + 1)
	}
	return min(max(r.Draw(ceiling), 0), ceiling)
}

func (r *Retry) take() bool {
	r.once.Do(func() { r.budget = rate.NewLimiter(rate.Every(retryBudgetRefill), retryBudgetSize) })
	return r.budget.AllowN(r.now(), 1)
}

type mintRetry struct {
	retry      *Retry
	secretType string
	waitLeft   time.Duration
	once       bool
	uncounted  bool
}

func (r *Retry) start(secretType string) *mintRetry {
	return &mintRetry{retry: r, secretType: secretType, waitLeft: mintWaitBudget}
}

func (r *Retry) startOnce(secretType string) *mintRetry {
	return &mintRetry{retry: r, secretType: secretType, once: true}
}

func (r *Retry) startUncounted() *mintRetry {
	return &mintRetry{retry: r, waitLeft: mintWaitBudget, uncounted: true}
}
func (m *mintRetry) count(outcome string, attempt int) {
	if m.retry == nil || m.uncounted {
		return
	}
	m.retry.attempts.Inc([2]string{"type", m.secretType}, [2]string{"outcome", outcome}, [2]string{"attempt", strconv.Itoa(attempt)})
}

func (m *mintRetry) again(ctx context.Context, attempt int, err error) bool {
	if m.retry == nil || m.once || attempt >= mintAttemptsPerCall {
		return false
	}
	var wait time.Duration
	var status *mintStatusError
	if errors.As(err, &status) && status.waitNamed {
		wait = status.wait
	} else {
		wait = m.retry.draw(min(backoffCeilings[attempt-1], m.waitLeft))
	}
	if wait > m.waitLeft || !retryFits(ctx, wait, m.retry.now()) || !m.retry.take() {
		return false
	}
	m.waitLeft -= wait
	return m.retry.sleep(ctx, wait) == nil
}

func retryFits(ctx context.Context, wait time.Duration, now time.Time) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	return !ok || deadline.Sub(now) > wait+mintAttemptTimeout
}
