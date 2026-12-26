//go:build unix

package catchuptest

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// RunClock is the one clock a test's replicas measure their rate slots against: a span from its
// start that only the test moves (Step). Each replica's monotonic clock is a RateClock of it, which
// runs at a rate of its own, so a test sets one replica's clock 10% slow and another's 10% fast
// against the same run.
type RunClock struct {
	mu  sync.Mutex
	now time.Duration
	// clocks is every RateClock made of the run.
	clocks []*RateClock
	// changed is closed, and made again, at each After and each wake.
	changed chan struct{}
}

// NewRunClock is a run clock at 0.
func NewRunClock() *RunClock { return &RunClock{changed: make(chan struct{})} }

// RateClock is one replica's monotonic clock (catch-up's slot clock): rate times the run clock's
// span. The replica's slot loop parks by asking After for its next wake, and the run's Step waits
// for each loop it woke to park again, so a test that steps the run in small steps samples each
// replica between its loop's turns, never in the middle of one.
type RateClock struct {
	run  *RunClock
	rate float64
	// waiters are the wakes asked and not yet given, parks counts the Afters asked, and woke the
	// count of Afters asked when the last wake was given.
	waiters     []rateWaiter
	parks, woke uint64
	// left is set by Leave: the replica's loop parks on the clock no more.
	left bool
}

type rateWaiter struct {
	at time.Duration
	ch chan struct{}
}

// Clock is a RateClock of r at rate, 1 for the run's own pace.
func (r *RunClock) Clock(rate float64) *RateClock {
	if rate <= 0 {
		panic(fmt.Sprintf("catchuptest: a rate clock's rate %v is not positive", rate))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := &RateClock{run: r, rate: rate}
	r.clocks = append(r.clocks, c)
	return c
}

// Run is the run clock c runs against, which every replica of the test shares.
func (c *RateClock) Run() *RunClock { return c.run }

// Rate is c's rate against the run.
func (c *RateClock) Rate() float64 { return c.rate }

// Now is c's span since the run's start, at c's rate.
func (c *RateClock) Now() time.Duration {
	c.run.mu.Lock()
	defer c.run.mu.Unlock()
	return c.at(c.run.now)
}

// At is c's reading at the run's span run.
func (c *RateClock) At(run time.Duration) time.Duration { return c.at(run) }

func (c *RateClock) at(run time.Duration) time.Duration {
	return time.Duration(float64(run) * c.rate)
}

// After is closed once c has passed d from now; a d of 0 or less is closed at once.
func (c *RateClock) After(d time.Duration) <-chan struct{} {
	r := c.run
	r.mu.Lock()
	defer r.mu.Unlock()
	c.parks++
	ch := make(chan struct{})
	if d <= 0 {
		close(ch)
		c.woke = c.parks
	} else {
		c.waiters = append(c.waiters, rateWaiter{at: c.at(r.now) + d, ch: ch})
	}
	r.signal()
	return ch
}

// Leave marks c's loop ended, as after its replica's Stop: Step waits for it no more.
func (c *RateClock) Leave() {
	c.run.mu.Lock()
	defer c.run.mu.Unlock()
	c.left = true
	c.run.signal()
}

// signal tells every wait of a change. r.mu is held.
func (r *RunClock) signal() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// Now is the run's span since its start.
func (r *RunClock) Now() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// Step moves the run d forward, gives each wake a clock has passed, and returns once each loop it
// woke has parked again (Settle).
func (r *RunClock) Step(t testing.TB, d time.Duration) {
	t.Helper()
	r.mu.Lock()
	r.now += d
	for _, c := range r.clocks {
		now := c.at(r.now)
		kept := c.waiters[:0]
		for _, w := range c.waiters {
			if w.at <= now {
				close(w.ch)
				c.woke = c.parks
				continue
			}
			kept = append(kept, w)
		}
		c.waiters = kept
	}
	r.signal()
	r.mu.Unlock()
	r.Settle(t)
}

// Settle returns once every clock of the run that gave a wake has parked again since, or left.
func (r *RunClock) Settle(t testing.TB) {
	t.Helper()
	testwait.UntilChanged(t, "every replica's slot loop to park on its clock again", func() (string, bool, <-chan struct{}) {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i, c := range r.clocks {
			if !c.left && c.woke != 0 && c.woke == c.parks {
				return fmt.Sprintf("clock %d (rate %v) woke at its park %d and has not parked again at run %s", i, c.rate, c.woke, r.now), false, r.changed
			}
		}
		return "", true, r.changed
	})
}
