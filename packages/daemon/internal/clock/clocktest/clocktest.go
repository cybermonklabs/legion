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

type Fake struct {
	mu      sync.Mutex
	now     time.Time
	pending []*timer
}

var _ clock.Clock = (*Fake)(nil)

func New(start time.Time) *Fake { return &Fake{now: start} }

func (c *Fake) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("clocktest: Advance(%v): a fake moves back only by Set", d))
	}
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	c.moveTo(target)
}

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
			if next.every > 0 {
				next.at = next.at.Add(next.every)
				c.pending = append(c.pending, next)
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

func (c *Fake) NewTicker(d time.Duration) clock.Ticker {
	if d <= 0 {
		panic(fmt.Sprintf("clocktest: NewTicker(%v): a ticker's interval is positive", d))
	}
	t := &timer{fake: c, c: make(chan time.Time, 1), every: d}
	c.arm(t, func(now time.Time) time.Time { return now.Add(d) })
	return ticker{t}
}

type ticker struct{ timer *timer }

func (t ticker) C() <-chan time.Time { return t.timer.c }

func (t ticker) Stop() { t.timer.Stop() }

func (c *Fake) AfterFunc(d time.Duration, f func()) clock.Timer {
	t := &timer{fake: c, f: f, own: true}
	c.arm(t, func(now time.Time) time.Time { return now.Add(d) })
	return t
}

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
	fake  *Fake
	at    time.Time
	c     chan time.Time
	f     func()
	own   bool
	every time.Duration
}

func (t *timer) C() <-chan time.Time { return t.c }

func (t *timer) Stop() bool {
	c := t.fake
	c.mu.Lock()
	defer c.mu.Unlock()
	armed := c.disarmLocked(t)
	drained := t.drainLocked()
	return armed || drained
}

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
