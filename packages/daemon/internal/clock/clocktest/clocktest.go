// Package clocktest is the fake for clock.Clock: a clock that moves only when the test moves it,
// and that tells the test what the code has armed on it.
//
// # The fake
//
// New is a fake whose Now stands at the moment it was given until the test moves it. It moves only
// by Advance or Set, and no timer of it fires by itself: a fake that is never moved is a clock
// whose timers never fire.
//
// # Moving it
//
// Advance and Set fire every timer due by the moment they move the fake to, in deadline order, the
// timers due together in the order they were armed. The fake reads each timer's deadline as that
// timer fires, so a timer which the firing of another arms inside the span fires in the same move.
// An AfterFunc's function runs on a goroutine of its own, and the move waits for it to return before
// it fires the next timer, so what a timer's function did is done when Advance returns. A function
// that waits for the test to act after the move holds the move for testwait.DefaultSpan; the fake
// has no test to fail, so the move then writes every goroutine's stack to stderr and panics, naming
// the timer. A channel timer (After, NewTimer, Sleep) is fired by a non-blocking send on its
// channel, whose buffer holds one.
//
// A timer armed for a moment the fake has already reached, a wait of zero or less, fires as it is
// armed, as the real clock's does, and is never pending: an AfterFunc's function starts on a
// goroutine of its own that the arming call does not wait for, a channel timer's send is made at
// once, a Sleep returns at once and a deadline context is ended before it is returned. That holds
// for a timer a function armed while a move fires it too, so the move does not wait for such a
// timer's function.
//
// # What is armed
//
// Armed is the deadlines pending on the fake, in order: every timer armed and neither fired nor
// stopped, a Sleep in progress and a deadline context not yet ended among them. AwaitArmed waits for
// them through testwait, as clockwork's BlockUntilContext does, so a test moves the fake past a
// deadline only once the code has armed it, and a failure names what the test expected and the
// deadlines it saw.
//
// # Deadline contexts
//
// WithTimeout and WithDeadline give a context that ends once the fake reaches its deadline, with
// context.DeadlineExceeded as its error and its cause, as a context derived from it does too. Its
// Deadline reports the parent's and never the fake's own: a fake deadline that reached pgx, nats.go
// or a net.Dialer would be compared there with the wall clock, and end the call at a moment the test
// never chose. Code that reads ctx.Deadline() for its own logic takes the deadline from its clock
// instead.
package clocktest

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Fake is a clock.Clock that moves only by Advance and Set. Its zero value is not ready; New makes
// one.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	pending []*timer
}

var _ clock.Clock = (*Fake)(nil)

// New is a fake whose Now is start until the test moves it.
func New(start time.Time) *Fake { return &Fake{now: start} }

func (c *Fake) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the fake d forward, firing every timer due by then. A fake moves back only by Set.
func (c *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("clocktest: Advance(%v): a fake moves back only by Set", d))
	}
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	c.moveTo(target)
}

// Set moves the fake to at, earlier or later, firing every timer due by then. A timer keeps the
// deadline it was armed for, so a move back fires none that a later move had not reached.
func (c *Fake) Set(at time.Time) { c.moveTo(at) }

func (c *Fake) moveTo(target time.Time) {
	for c.mu.Lock(); ; c.mu.Lock() {
		next := c.dueLocked(target)
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		c.disarmLocked(next)
		if next.at.After(c.now) {
			c.now = next.at
		}
		if next.c != nil {
			select {
			case next.c <- next.at:
			default:
			}
			c.mu.Unlock()
			continue
		}
		f, own := next.f, next.own
		c.mu.Unlock()
		if !own {
			f()
			continue
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f()
		}()
		awaitFunction(done, next.at)
	}
}

func awaitFunction(done <-chan struct{}, at time.Time) {
	bound := time.NewTimer(testwait.DefaultSpan)
	defer bound.Stop()
	select {
	case <-done:
	case <-bound.C:
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		what := fmt.Sprintf("clocktest: the function of an AfterFunc due at %s has not returned %s after the move started it", at, testwait.DefaultSpan)
		fmt.Fprintf(os.Stderr, "%s; every goroutine's stack:\n%s\n", what, stacks)
		panic(what)
	}
}

func (c *Fake) dueLocked(target time.Time) *timer {
	var next *timer
	for _, t := range c.pending {
		if !t.at.After(target) && (next == nil || t.at.Before(next.at)) {
			next = t
		}
	}
	return next
}

// Armed is the deadline of every pending timer, earliest first.
func (c *Fake) Armed() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armedLocked()
}

func (c *Fake) armedLocked() []time.Time {
	deadlines := make([]time.Time, len(c.pending))
	for i, t := range c.pending {
		deadlines[i] = t.at
	}
	slices.SortStableFunc(deadlines, time.Time.Compare)
	return deadlines
}

// AwaitArmed waits until at least n timers are pending on the fake and returns their deadlines,
// earliest first. what names what the test waits to see armed; a failure prints it with the
// deadlines last seen pending.
func (c *Fake) AwaitArmed(t testing.TB, what string, n int) []time.Time {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s (at least %d timers armed on the fake clock)", what, n), func() ([]time.Time, bool) {
		armed := c.Armed()
		return armed, len(armed) >= n
	})
}

func (c *Fake) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

func (c *Fake) NewTimer(d time.Duration) clock.Timer {
	t := &timer{fake: c, c: make(chan time.Time, 1)}
	c.arm(t, func(now time.Time) time.Time { return now.Add(d) })
	return t
}

func (c *Fake) AfterFunc(d time.Duration, f func()) clock.Timer {
	t := &timer{fake: c, f: f, own: true}
	c.arm(t, func(now time.Time) time.Time { return now.Add(d) })
	return t
}

// Sleep waits until the fake reaches d from now, or returns ctx's error once ctx ends first. A wait
// of zero or less returns at once.
func (c *Fake) Sleep(ctx context.Context, d time.Duration) error {
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Fake) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, func(now time.Time) time.Time { return now.Add(d) })
}

func (c *Fake) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, func(time.Time) time.Time { return at })
}

func (c *Fake) arm(t *timer, due func(now time.Time) time.Time) {
	c.mu.Lock()
	fire := c.placeLocked(t, due(c.now))
	c.mu.Unlock()
	fire()
}

func (c *Fake) placeLocked(t *timer, at time.Time) func() {
	t.at = at
	if at.After(c.now) {
		c.pending = append(c.pending, t)
		return func() {}
	}
	switch {
	case t.c != nil:
		select {
		case t.c <- at:
		default:
		}
		return func() {}
	case t.own:
		return func() { go t.f() }
	default:
		return t.f
	}
}

func (c *Fake) disarmLocked(t *timer) bool {
	i := slices.Index(c.pending, t)
	if i < 0 {
		return false
	}
	c.pending = slices.Delete(c.pending, i, i+1)
	return true
}

type timer struct {
	fake *Fake
	at   time.Time
	c    chan time.Time
	f    func()
	own  bool
}

func (t *timer) C() <-chan time.Time { return t.c }

// Stop reports true for a timer it disarmed and for one whose value nobody received, which it
// takes back, as time.Timer's Stop does since Go 1.23 (runtime/time.go, timerchandrain): a move
// disarms a channel timer and leaves its value in the channel, so the timer is not pending, yet
// `if !t.Stop() { <-t.C() }` must not wait for the value this call took.
func (t *timer) Stop() bool {
	c := t.fake
	c.mu.Lock()
	defer c.mu.Unlock()
	armed := c.disarmLocked(t)
	drained := t.drainLocked()
	return armed || drained
}

// Reset arms the timer again for d from now, and reports what Stop would have.
func (t *timer) Reset(d time.Duration) bool {
	c := t.fake
	c.mu.Lock()
	armed := c.disarmLocked(t)
	drained := t.drainLocked()
	fire := c.placeLocked(t, c.now.Add(d))
	c.mu.Unlock()
	fire()
	return armed || drained
}

func (t *timer) drainLocked() bool {
	if t.c == nil {
		return false
	}
	select {
	case <-t.c:
		return true
	default:
		return false
	}
}

func (c *Fake) withDeadline(parent context.Context, due func(now time.Time) time.Time) (context.Context, context.CancelFunc) {
	inner, cancelInner := context.WithCancelCause(parent)
	ctx := &deadlineContext{Context: inner, cancelInner: cancelInner, done: make(chan struct{})}
	ctx.timer = &timer{fake: c, f: func() { ctx.end(context.DeadlineExceeded, context.DeadlineExceeded) }}
	cancel := func() { ctx.end(context.Canceled, context.Canceled) }
	if err := inner.Err(); err != nil {
		ctx.end(err, context.Cause(inner))
		return ctx, cancel
	}
	c.arm(ctx.timer, due)
	context.AfterFunc(inner, func() { ctx.end(inner.Err(), context.Cause(inner)) })
	return ctx, cancel
}

type deadlineContext struct {
	context.Context
	cancelInner context.CancelCauseFunc
	timer       *timer
	done        chan struct{}

	mu     sync.Mutex
	ending bool
	err    error
}

func (ctx *deadlineContext) Done() <-chan struct{} {
	ctx.endWithParent()
	return ctx.done
}

func (ctx *deadlineContext) Err() error {
	ctx.endWithParent()
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.err
}

func (ctx *deadlineContext) endWithParent() {
	if err := ctx.Context.Err(); err != nil {
		ctx.end(err, context.Cause(ctx.Context))
	}
}

func (ctx *deadlineContext) end(err, cause error) {
	ctx.mu.Lock()
	if ctx.ending {
		ctx.mu.Unlock()
		<-ctx.done
		return
	}
	ctx.ending = true
	ctx.mu.Unlock()
	ctx.timer.Stop()
	ctx.cancelInner(cause)
	ctx.mu.Lock()
	ctx.err = err
	close(ctx.done)
	ctx.mu.Unlock()
}
