package clocktest

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

type Fake struct {
	mu      sync.Mutex
	held    bool
	now     time.Time
	added   time.Duration
	stepped time.Duration
	arms    uint64
	pending []*timer
	changed chan struct{}
}

var _ clock.Clock = (*Fake)(nil)

func New(start time.Time) *Fake { return &Fake{now: start} }

func Held() *Fake { return &Fake{held: true} }

func WithNow(c clock.Clock, now func() time.Time) clock.Clock {
	return nowFrom{Clock: c, now: now}
}

type nowFrom struct {
	clock.Clock
	now func() time.Time
}

func (c nowFrom) Now() time.Time { return c.now() }

func (c *Fake) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowLocked().Add(c.stepped)
}

func (c *Fake) StepWall(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stepped += d
}

func (c *Fake) nowLocked() time.Time {
	if c.held {
		return time.Now().Add(c.added)
	}
	return c.now
}

func (c *Fake) setLocked(at time.Time) {
	c.changedLocked()
	if c.held {
		c.added = at.Sub(time.Now())
		return
	}
	c.now = at
}

func (c *Fake) Advance(d time.Duration) {
	if d < 0 {
		panic(fmt.Sprintf("clocktest: Advance(%v): a fake moves back only by Set", d))
	}
	c.mu.Lock()
	c.moveLocked(c.nowLocked().Add(d), false, sharedWait)
}

func (c *Fake) Set(at time.Time) { c.moveTo(at) }

func (c *Fake) SetWhen(to func(now time.Time, armed []time.Time) (time.Time, bool)) ([]time.Time, bool) {
	c.mu.Lock()
	armed := c.armedLocked()
	target, move := to(c.nowLocked(), armed)
	if !move {
		c.mu.Unlock()
		return armed, false
	}
	c.moveLocked(target, true, sharedWait)
	return armed, true
}

func (c *Fake) MoveAtEachArm(t testing.TB) {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	wait := func(_ string, done <-chan struct{}) {
		select {
		case <-done:
		case <-stop:
		}
	}
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			c.mu.Lock()
			if c.changed == nil {
				c.changed = make(chan struct{})
			}
			changed, armed := c.changed, c.armedLocked()
			if len(armed) > 0 {
				c.moveLocked(armed[0], true, wait)
				continue
			}
			c.mu.Unlock()
			select {
			case <-changed:
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func (c *Fake) moveTo(target time.Time) {
	c.mu.Lock()
	c.moveLocked(target, true, sharedWait)
}

func (c *Fake) moveLocked(target time.Time, back bool, wait func(what string, done <-chan struct{})) {
	for ; ; c.mu.Lock() {
		next := c.dueLocked(target)
		if next == nil {
			if back || target.After(c.nowLocked()) {
				c.setLocked(target)
			}
			c.mu.Unlock()
			return
		}
		c.disarmLocked(next)
		if next.at.After(c.nowLocked()) {
			c.setLocked(next.at)
		}
		if next.c != nil {
			select {
			case next.c <- next.at.Add(c.stepped):
			default:
			}
			c.mu.Unlock()
			continue
		}
		f, own, due := next.f, next.own, next.at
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
		what := fmt.Sprintf("the function of the AfterFunc due at %s, which a move to %s fired, to return",
			due.Format(time.RFC3339Nano), target.Format(time.RFC3339Nano))
		wait(what, done)
	}
}

func sharedWait(what string, done <-chan struct{}) {
	if _, err := testwait.ReceiveInHelper("clocktest", what, done); err != nil {
		panic(err)
	}
}

func (c *Fake) StartMove(what string, target time.Time) (join func(t testing.TB)) {
	started := &startedMove{returned: make(chan struct{})}
	go func() {
		defer close(started.returned)
		c.mu.Lock()
		c.moveLocked(target, false, started.waitFor)
	}()
	return func(t testing.TB) {
		t.Helper()
		testwait.Until(t, what+" to return", func() (string, bool) {
			select {
			case <-started.returned:
				return "", true
			default:
				return started.reading(), false
			}
		})
	}
}

type startedMove struct {
	returned chan struct{}

	mu      sync.Mutex
	waiting string
}

func (m *startedMove) waitFor(what string, done <-chan struct{}) {
	m.mu.Lock()
	m.waiting = what
	m.mu.Unlock()
	<-done
	m.mu.Lock()
	m.waiting = ""
	m.mu.Unlock()
}

func (m *startedMove) reading() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waiting == "" {
		return "the move waits for no timer's function"
	}
	return "the move waits for " + m.waiting
}

func (c *Fake) dueLocked(target time.Time) *timer {
	var next *timer
	for _, t := range c.pending {
		if t.at.After(target) {
			continue
		}
		if next == nil || t.at.Before(next.at) || (t.at.Equal(next.at) && t.seq < next.seq) {
			next = t
		}
	}
	return next
}

func (c *Fake) Arms() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return int(c.arms)
}

func (c *Fake) Armed() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.armedLocked()
}

func (c *Fake) armedLocked() []time.Time {
	pending := make([]*timer, len(c.pending))
	for i, t := range c.pending {
		pending[i] = &timer{at: t.at, seq: t.seq}
	}
	slices.SortFunc(pending, func(a, b *timer) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return cmp.Compare(a.seq, b.seq)
	})
	deadlines := make([]time.Time, len(pending))
	for i, t := range pending {
		deadlines[i] = t.at
	}
	return deadlines
}

func (c *Fake) AwaitArmed(t testing.TB, what string, n int) []time.Time {
	t.Helper()
	return c.awaitArmed(t, fmt.Sprintf("%s (at least %d timers armed on the fake clock)", what, n), func(armed []time.Time) bool {
		return len(armed) >= n
	})
}

func (c *Fake) AwaitArmedAt(t testing.TB, what string, at time.Time) []time.Time {
	t.Helper()
	return c.awaitArmed(t, what+" armed for "+at.Format(time.RFC3339Nano), func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, at.Equal)
	})
}

func (c *Fake) AwaitArmedCountAt(t testing.TB, what string, at time.Time, n int) []time.Time {
	t.Helper()
	return c.awaitArmed(t, fmt.Sprintf("%s armed %d times for %s", what, n, at.Format(time.RFC3339Nano)), func(armed []time.Time) bool {
		return len(slices.DeleteFunc(slices.Clone(armed), func(deadline time.Time) bool { return !deadline.Equal(at) })) >= n
	})
}

func (c *Fake) AwaitArmedWhere(t testing.TB, what string, holds func(armed []time.Time) bool) []time.Time {
	t.Helper()
	return c.awaitArmed(t, what, holds)
}

func (c *Fake) awaitArmed(t testing.TB, what string, holds func(armed []time.Time) bool) []time.Time {
	t.Helper()
	var held []time.Time
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		armed, reading, changed := c.armedReading()
		if !holds(armed) {
			return reading, false, changed
		}
		held = armed
		return reading, true, changed
	})
	return held
}

func (c *Fake) armedReading() ([]time.Time, string, <-chan struct{}) {
	c.mu.Lock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	now, armed, changed := c.nowLocked(), c.armedLocked(), c.changed
	c.mu.Unlock()
	if len(armed) == 0 {
		return armed, fmt.Sprintf("no timer armed, the fake at %v", now), changed
	}
	return armed, fmt.Sprintf("%d timers armed, due at %v, the fake at %v", len(armed), armed, now), changed
}

func (c *Fake) changedLocked() {
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

func (c *Fake) After(d time.Duration) <-chan time.Time { return c.NewTimer(d).C() }

func (c *Fake) NewTimer(d time.Duration) clock.Timer {
	t := &timer{fake: c, c: make(chan time.Time, 1)}
	c.arm(t, func(now time.Time) time.Time { return now.Add(d) })
	return t
}

func (c *Fake) NewTimerAt(at time.Time) clock.Timer {
	t := &timer{fake: c, c: make(chan time.Time, 1)}
	c.arm(t, func(time.Time) time.Time { return at.Add(-c.stepped) })
	return t
}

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
	return c.withDeadline(ctx, func(now time.Time) time.Time { return now.Add(d) }, context.DeadlineExceeded)
}

func (c *Fake) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, func(now time.Time) time.Time { return now.Add(d) }, cmp.Or(cause, context.DeadlineExceeded))
}

func (c *Fake) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, func(time.Time) time.Time { return at.Add(-c.stepped) }, context.DeadlineExceeded)
}

func (c *Fake) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return c.withDeadline(ctx, func(time.Time) time.Time { return at.Add(-c.stepped) }, cmp.Or(cause, context.DeadlineExceeded))
}
func (c *Fake) arm(t *timer, due func(now time.Time) time.Time) {
	c.mu.Lock()
	fire := c.placeLocked(t, due(c.nowLocked()))
	c.mu.Unlock()
	fire()
}

func (c *Fake) placeLocked(t *timer, at time.Time) func() {
	c.changedLocked()
	c.arms++
	t.at, t.seq = at, c.arms
	if at.After(c.nowLocked()) {
		t.armed = true
		c.pending = append(c.pending, t)
		if ahead := at.Sub(c.nowLocked()); ahead >= time.Second {
			traceArm8440(c, at, ahead)
		}
		return func() {}
	}
	t.armed = false
	switch {
	case t.c != nil:
		select {
		case t.c <- c.nowLocked().Add(c.stepped):
		default:
		}
		return func() {}
	case t.own:
		return func() { go t.f() }
	default:
		return t.f
	}
}

// traceArm8440 writes the arm of a timer to standard error with its callers in envoy: a log-only
// overlay of INFRA-8440's tester for a cause read, never merged.
func traceArm8440(c *Fake, at time.Time, ahead time.Duration) {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var path []string
	for len(path) < 12 {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "sjawhar/envoy") && !strings.Contains(frame.Function, "clocktest.") {
			path = append(path, frame.Function[strings.LastIndex(frame.Function, "/")+1:]+" line "+fmt.Sprint(frame.Line))
		}
		if !more {
			break
		}
	}
	_, _ = fmt.Fprintf(os.Stderr, "TRACE8440 %s fake %p armed for %s, %s ahead of its now: %s\n",
		time.Now().UTC().Format("15:04:05.000000"), c, at.UTC().Format("15:04:05.000000"), ahead, strings.Join(path, " <- "))
}

func (c *Fake) disarmLocked(t *timer) {
	c.changedLocked()
	t.armed = false
	if i := slices.Index(c.pending, t); i >= 0 {
		c.pending = slices.Delete(c.pending, i, i+1)
	}
}

type timer struct {
	fake  *Fake
	at    time.Time
	seq   uint64
	armed bool
	c     chan time.Time
	f     func()
	own   bool
}

func (t *timer) C() <-chan time.Time { return t.c }

func (t *timer) Stop() bool {
	c := t.fake
	c.mu.Lock()
	defer c.mu.Unlock()
	was := t.armed
	if was {
		c.disarmLocked(t)
	}
	drained := t.drainLocked()
	return was || drained
}

func (t *timer) Reset(d time.Duration) bool {
	c := t.fake
	c.mu.Lock()
	return t.resetLocked(c.nowLocked().Add(d))
}

func (t *timer) ResetAt(at time.Time) bool {
	c := t.fake
	c.mu.Lock()
	return t.resetLocked(at.Add(-c.stepped))
}

func (t *timer) resetLocked(at time.Time) bool {
	c := t.fake
	was := t.armed
	if was {
		c.disarmLocked(t)
	}
	drained := t.drainLocked()
	fire := c.placeLocked(t, at)
	c.mu.Unlock()
	fire()
	return was || drained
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

func (c *Fake) withDeadline(parent context.Context, due func(now time.Time) time.Time, cause error) (context.Context, context.CancelFunc) {
	inner, cancelInner := context.WithCancelCause(parent)
	var above *deadlineContext
	if parent.Done() != nil {
		above = aboveOf(parent, c)
	}
	ctx := &deadlineContext{Context: inner, cancelInner: cancelInner, above: above, done: make(chan struct{})}
	ctx.timer = &timer{fake: c, f: func() {
		ctx.settle()
		ctx.end(context.DeadlineExceeded, cause)
	}}
	cancel := func() { ctx.end(context.Canceled, context.Canceled) }
	if ctx.settle(); ctx.ended() {
		return ctx, cancel
	}
	shared := above != nil && parent.Done() == above.Done()
	c.mu.Lock()
	ctx.due = due(c.nowLocked())
	fire := func() {}
	if shared && !ctx.above.due.After(ctx.due) {
		ctx.due = ctx.above.due
	} else {
		fire = c.placeLocked(ctx.timer, ctx.due)
	}
	c.mu.Unlock()
	fire()
	context.AfterFunc(inner, func() { ctx.end(inner.Err(), context.Cause(inner)) })
	return ctx, cancel
}

type fakeDeadlineKey struct{}

func aboveOf(parent context.Context, c *Fake) *deadlineContext {
	for v := parent.Value(fakeDeadlineKey{}); v != nil; {
		above := v.(*deadlineContext)
		if above.timer.fake == c {
			return above
		}
		v = above.Context.Value(fakeDeadlineKey{})
	}
	return nil
}

type deadlineContext struct {
	context.Context
	cancelInner context.CancelCauseFunc
	timer       *timer
	above       *deadlineContext
	done        chan struct{}
	due         time.Time

	mu     sync.Mutex
	ending bool
	err    error
}

func (ctx *deadlineContext) Done() <-chan struct{} {
	ctx.settle()
	return ctx.done
}

func (ctx *deadlineContext) Err() error {
	ctx.settle()
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.err
}

func (ctx *deadlineContext) Value(key any) any {
	if key == (fakeDeadlineKey{}) {
		return ctx
	}
	return ctx.Context.Value(key)
}

func (ctx *deadlineContext) settle() {
	if err := ctx.Context.Err(); err != nil {
		ctx.end(err, context.Cause(ctx.Context))
		return
	}
	if ctx.above == nil {
		return
	}
	ctx.above.settle()
	if err, ended := ctx.above.result(); ended {
		ctx.end(err, context.Cause(ctx.above))
	}
}

func (ctx *deadlineContext) ended() bool {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.ending
}

func (ctx *deadlineContext) result() (error, bool) {
	if !ctx.ended() {
		return nil, false
	}
	<-ctx.done
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	return ctx.err, true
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
