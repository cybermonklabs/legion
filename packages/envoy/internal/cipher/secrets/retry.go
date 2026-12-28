package secrets

import (
	"context"
	"errors"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/clock"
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
	Now   func() time.Time
	Sleep func(ctx context.Context, wait time.Duration) error
	Draw  func(ceiling time.Duration) time.Duration
	Bound func(d time.Duration, end func()) (stop func() bool)
	// Deadline is where a test's upstream calls give up, in place of mintAttemptTimeout and
	// revokeTimeout. An attempt follows Bound where that is set; a revocation reads Deadline alone.
	// Production leaves it zero, which keeps both.
	Deadline clock.Deadline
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

var defaultGiveUp func() (end time.Time, bounded bool)

// DefaultDeadlineForTest takes testwait.MainGiveUpAt and gives each Retry whose Deadline is zero, a
// minter's nil Retry too, the end it answers, so a slow machine does not end a call a test's own
// stand-in is still answering. Each call asks giveUp again, since a TestMain that runs its tests
// twice has a later end in the second run. Where the binary has no deadline (bounded false, as under
// -timeout 0), production's bounds hold. A test binary's TestMain calls it before any test runs, so
// a Retry reads the default without a lock; production never calls it.
func DefaultDeadlineForTest(giveUp func() (end time.Time, bounded bool)) { defaultGiveUp = giveUp }

func (r *Retry) deadline() clock.Deadline {
	if r != nil && !r.Deadline.IsZero() {
		return r.Deadline
	}
	if defaultGiveUp != nil {
		if end, bounded := defaultGiveUp(); bounded {
			return clock.DeadlineAt(end, true)
		}
	}
	return clock.Deadline{}
}

// attemptContext is the context one attempt runs under: parent, ended once mintAttemptTimeout has
// passed on the Retry's Bound, when it fails as a deadline does (context.DeadlineExceeded), as
// context.WithTimeout's would. A nil Retry, or one with no Bound, is context.WithTimeout itself,
// ended at the Retry's Deadline where a test gives one.
func (r *Retry) attemptContext(parent context.Context) (context.Context, context.CancelFunc) {
	if r == nil || r.Bound == nil {
		return r.deadline().WithTimeout(clock.Real(), parent, mintAttemptTimeout)
	}
	ctx, cancel := context.WithCancelCause(parent)
	stop := r.Bound(mintAttemptTimeout, func() { cancel(context.DeadlineExceeded) })
	return boundContext{ctx}, func() {
		stop()
		cancel(context.Canceled)
	}
}

// boundContext is an attempt's context whose Bound ended it: its Err is context.DeadlineExceeded,
// the error a timeout gives, so a caller reads a bound that ended an attempt as it reads a
// deadline (classify, AppFailure); an end its parent caused keeps the parent's error.
type boundContext struct{ context.Context }

func (c boundContext) Err() error {
	err := c.Context.Err()
	if err != nil && errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return err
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
