package clocktest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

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

// AfterSleep is noted as the clocks of a machine read it that slept for slept since: the wall clock went on, and the
// monotonic one stood still. No other way to make a time moves one reading without the other.
func AfterSleep(t *testing.T, noted time.Time, slept time.Duration) time.Time {
	t.Helper()
	now := noted.Add(slept)
	(*struct {
		wall uint64
		ext  int64
		loc  *time.Location
	})(unsafe.Pointer(&now)).ext -= int64(slept)
	if now.Sub(noted) != 0 || now.Round(0).Sub(noted.Round(0)) != slept {
		t.Fatalf("UNKNOWN: the clocks say %s and %s after a sleep of %s, want none and all of it", now.Sub(noted), now.Round(0).Sub(noted.Round(0)), slept)
	}
	return now
}

func WithNow(c clock.Clock, now func() time.Time) clock.Clock {
	return nowFrom{Clock: c, now: now}
}

type nowFrom struct {
	clock.Clock
	now func() time.Time
}

func (c nowFrom) Now() time.Time { return c.now() }

// Ahead is c with its hands moved on by by. A time that it is asked to wait for is one of its own.
func Ahead(c clock.Clock, by time.Duration) clock.Clock { return ahead{c, by} }

type ahead struct {
	clock.Clock
	by time.Duration
}

func (a ahead) Now() time.Time { return a.Clock.Now().Add(a.by) }

func (a ahead) NewTimer(d time.Duration) clock.Timer { return aheadTimer{a.Clock.NewTimer(d), a.by} }

func (a ahead) NewTimerAt(at time.Time) clock.Timer {
	return aheadTimer{a.Clock.NewTimerAt(at.Add(-a.by)), a.by}
}

func (a ahead) AfterFunc(d time.Duration, f func()) clock.Timer {
	return aheadTimer{a.Clock.AfterFunc(d, f), a.by}
}

func (a ahead) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return a.Clock.WithDeadline(ctx, at.Add(-a.by))
}

func (a ahead) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return a.Clock.WithDeadlineCause(ctx, at.Add(-a.by), cause)
}

type aheadTimer struct {
	clock.Timer
	by time.Duration
}

func (a aheadTimer) ResetAt(at time.Time) bool { return a.Timer.ResetAt(at.Add(-a.by)) }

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
	return c.moveWhen(to, true)
}

// AdvanceWhen asks the same question as SetWhen, under the hold of the fake's lock that the
// move begins with, but never moves the fake back. It fires every timer due by the target, even
// when the target is no later than the fake's present. If the fake passes the target while a
// timer's function runs, the move leaves it there.
func (c *Fake) AdvanceWhen(to func(now time.Time, armed []time.Time) (time.Time, bool)) ([]time.Time, bool) {
	return c.moveWhen(to, false)
}

func (c *Fake) moveWhen(to func(now time.Time, armed []time.Time) (time.Time, bool), back bool) ([]time.Time, bool) {
	c.mu.Lock()
	armed := c.armedLocked()
	target, move := to(c.nowLocked(), armed)
	if !move {
		c.mu.Unlock()
		return armed, false
	}
	c.moveLocked(target, back, sharedWait)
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
	watch, stopWatching := context.WithCancel(parent)
	holder, setCause := context.WithCancelCause(context.WithoutCancel(parent))
	var valueAncestor *deadlineContext
	parentDone := parent.Done()
	if parentDone != nil {
		valueAncestor, _ = parent.Value(fakeDeadlineKey{}).(*deadlineContext)
	}
	ctx := &deadlineContext{
		watch: watch, stopWatching: stopWatching, setCause: setCause, valueAncestor: valueAncestor,
		signal: deadlineSignal{Context: holder, done: make(chan struct{})},
	}
	ctx.relay, ctx.stopRelay = context.WithCancel(&ctx.signal)
	ctx.timer = timer{fake: c, f: func() {
		ctx.settle()
		ctx.end(context.DeadlineExceeded, cause)
	}}
	cancel := func() {
		ctx.settle()
		ctx.end(context.Canceled, context.Canceled)
	}
	if ctx.settle(); ctx.relay.Err() != nil {
		return ctx, cancel
	}
	c.arm(&ctx.timer, due)
	context.AfterFunc(watch, ctx.settle)
	return ctx, cancel
}

type fakeDeadlineKey struct{}

type deadlineSignal struct {
	context.Context
	done      chan struct{}
	err       error
	mu        sync.Mutex
	propagate func()
}

func (s *deadlineSignal) Done() <-chan struct{} { return s.done }

func (s *deadlineSignal) Err() error {
	select {
	case <-s.done:
		return s.err
	default:
		return nil
	}
}

func (s *deadlineSignal) AfterFunc(propagate func()) func() bool {
	s.mu.Lock()
	s.propagate = propagate
	s.mu.Unlock()
	return func() bool { return s.takePropagation() != nil }
}

func (s *deadlineSignal) takePropagation() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	propagate := s.propagate
	s.propagate = nil
	return propagate
}

type deadlineContext struct {
	relay         context.Context
	stopRelay     context.CancelFunc
	watch         context.Context
	stopWatching  context.CancelFunc
	setCause      context.CancelCauseFunc
	valueAncestor *deadlineContext
	signal        deadlineSignal
	timer         timer
	finish        sync.Once
}

func (ctx *deadlineContext) Deadline() (time.Time, bool) { return ctx.watch.Deadline() }

func (ctx *deadlineContext) Done() <-chan struct{} {
	ctx.settle()
	return ctx.relay.Done()
}

func (ctx *deadlineContext) Err() error {
	ctx.settle()
	return ctx.relay.Err()
}

func (ctx *deadlineContext) Value(key any) any {
	if key == (fakeDeadlineKey{}) {
		return ctx
	}
	v := ctx.relay.Value(key)
	if v == ctx.relay {
		ctx.settle()
	}
	return v
}

func (ctx *deadlineContext) settle() {
	if err := ctx.relay.Err(); err != nil {
		ctx.end(err, context.Cause(ctx.relay))
		return
	}
	err := ctx.watch.Err()
	if err == nil && ctx.valueAncestor != nil {
		ctx.valueAncestor.settle()
		err = ctx.watch.Err()
	}
	if err != nil {
		ctx.end(err, context.Cause(ctx.watch))
	}
}

func (ctx *deadlineContext) end(err, cause error) {
	ctx.finish.Do(func() {
		ctx.timer.Stop()
		ctx.setCause(cause)
		ctx.signal.err = err
		close(ctx.signal.done)
		ctx.signal.takePropagation()()
		ctx.stopRelay()
		ctx.stopWatching()
	})
}
