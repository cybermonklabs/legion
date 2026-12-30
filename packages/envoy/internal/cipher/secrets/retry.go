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
	Bound    func(d time.Duration, end func()) (stop func() bool)
	attempts *metrics.Counter

	once   sync.Once
	budget *rate.Limiter
}

func NewRetry(r *metrics.Registry) *Retry {
	return &Retry{attempts: r.NewCounter("broker_mint_attempts_total",
		"Attempts of the calls the minters make upstream, by the secret's type, the GitHub App's id for a GitHub App's mint, the outcome (ok, upstream, rate_limited, refused, cancelled) and the attempt's number (1 to 3).")}
}

func MintAttempts(err error) int {
	var attempts *attemptsError
	if errors.As(err, &attempts) {
		return attempts.attempts
	}
	return 0
}

// MintUnanswered reports whether any attempt could have minted a token without a usable response.
func MintUnanswered(err error) bool {
	var attempts *attemptsError
	return errors.As(err, &attempts) && attempts.unanswered
}

type attemptsError struct {
	err        error
	attempts   int
	unanswered bool
}

func (e *attemptsError) Error() string { return e.err.Error() }

func (e *attemptsError) Unwrap() error { return e.err }

func withAttempts(err, call error) error {
	if attempts := MintAttempts(call); attempts > 0 {
		return &attemptsError{err: err, attempts: attempts, unanswered: MintUnanswered(call)}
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

// attemptContext is the context one attempt runs under: parent, ended once mintAttemptTimeout has
// passed on the Retry's Bound, when it fails as a deadline does (context.DeadlineExceeded), as
// context.WithTimeout's would. A nil Retry, or one with no Bound, is context.WithTimeout itself.
func (r *Retry) attemptContext(parent context.Context) (context.Context, context.CancelFunc) {
	if r == nil || r.Bound == nil {
		return context.WithTimeout(parent, mintAttemptTimeout)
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
	app        string
	waitLeft   time.Duration
	once       bool
	uncounted  bool
}

func (r *Retry) start(secretType string) *mintRetry {
	return &mintRetry{retry: r, secretType: secretType, waitLeft: mintWaitBudget}
}

// startApp counts a GitHub App's mint under its App, and serves that App's rate_limited attempts
// at 0 from its first mint: a reader of increase() takes a counter's first sample as its baseline,
// so only an attempt refused after a scrape read that 0 counts.
func (r *Retry) startApp(secretType, appID string) *mintRetry {
	if r != nil {
		for attempt := 1; attempt <= mintAttemptsPerCall; attempt++ {
			r.attempts.Declare([2]string{"type", secretType}, [2]string{"app", appID},
				[2]string{"outcome", attemptRateLimited}, [2]string{"attempt", strconv.Itoa(attempt)})
		}
	}
	return &mintRetry{retry: r, secretType: secretType, app: appID, waitLeft: mintWaitBudget}
}

func (r *Retry) startOnce(secretType string) *mintRetry {
	return &mintRetry{retry: r, secretType: secretType, once: true}
}

func (r *Retry) startUncounted(appID string) *mintRetry {
	return &mintRetry{retry: r, app: appID, waitLeft: mintWaitBudget, uncounted: true}
}

func (m *mintRetry) count(outcome string, attempt int) {
	if m.retry == nil || m.uncounted {
		return
	}
	labels := make([][2]string, 0, 4)
	labels = append(labels, [2]string{"type", m.secretType})
	if m.app != "" {
		labels = append(labels, [2]string{"app", m.app})
	}
	m.retry.attempts.Inc(append(labels, [2]string{"outcome", outcome}, [2]string{"attempt", strconv.Itoa(attempt)})...)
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
