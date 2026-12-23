// Package clock is the time Envoy's code reads and waits on.
//
// # One clock per module
//
// Code whose timers, waits or deadlines a test asserts takes a Clock, through a field that
// defaults to Real, and a test hands it a clocktest.Fake. There is one Clock and one fake for the
// whole module: a package that needs only some of Clock's methods declares a narrowing of it, an
// interface of its own whose methods have Clock's signatures, so Real and the fake fit every one
// and no package keeps a clock or a fake of its own. The rule this serves is R4 of
// dispatch://INFRA-3149's approved spec (dispatch://INFRA-3149/spec#b-r4): no test passes or fails
// because it read a clock.
//
// # The fake tells the test when a timer is armed
//
// A clocktest.Fake moves only when the test moves it, and it reports the deadlines the code has
// armed on it (Armed, AwaitArmed). A test therefore moves time past a deadline only once the code
// has armed it, and a test that waits for an arm that never comes fails naming the deadline it
// expected and the ones it saw, never a moment of the machine's own clock.
//
// # testing/synctest or the fake
//
// Code with no real network I/O is tested under testing/synctest, whose bubble fakes the time
// package itself and whose synctest.Wait says when every goroutine in it is blocked; such code may
// call the time package directly. Code over a real PostgreSQL or NATS cannot run in a bubble: a
// goroutine blocked on a socket is not durably blocked, so the bubble's clock would never move. Such
// code takes a Clock, and its test drives a clocktest.Fake.
package clock

import (
	"context"
	"math"
	"time"
)

// Clock is what time it is, and every way to wait for a later one.
type Clock interface {
	Now() time.Time
	// After is a channel that receives the time once d has passed.
	After(d time.Duration) <-chan time.Time
	// NewTimer is a Timer whose channel receives the time once d has passed.
	NewTimer(d time.Duration) Timer
	// NewTimerAt is a Timer whose channel receives the time once the clock reaches at, armed
	// for that instant in one step, as Timer.ResetAt arms one again. An at the clock has already
	// reached fires the timer at once, as a NewTimer of zero or less does.
	NewTimerAt(at time.Time) Timer
	// AfterFunc calls f on a goroutine of its own once d has passed. Its Timer's C is nil.
	AfterFunc(d time.Duration, f func()) Timer
	// Sleep waits d, or returns ctx's error once ctx ends first.
	Sleep(ctx context.Context, d time.Duration) error
	// WithTimeout is a context that ends with context.DeadlineExceeded once d has passed.
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
	// WithTimeoutCause is WithTimeout whose end at d carries cause (context.Cause), as
	// context.WithTimeoutCause's does: its Err is context.DeadlineExceeded at d, with cause as its
	// cause, or context.DeadlineExceeded when cause is nil, and context.Canceled, as error and
	// cause both, once its cancel runs first. A d of zero or less ends it before it is returned.
	WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc)
	// WithDeadline is a context that ends with context.DeadlineExceeded at at.
	WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc)
	// WithDeadlineCause is WithDeadline whose end at at carries cause (context.Cause), as
	// context.WithDeadlineCause's does: its Err is context.DeadlineExceeded at at, with cause as its
	// cause, or context.DeadlineExceeded when cause is nil, and context.Canceled, as error and cause
	// both, once its cancel runs first. A parent that ends first gives it the parent's error and
	// cause, so a cause tells the deadline that ended a context from its parent's.
	WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc)
}

// Timer is one armed wait, as time.Timer is.
type Timer interface {
	// C is the channel a timer from NewTimer sends on; nil for one from AfterFunc.
	C() <-chan time.Time
	// Stop disarms the timer, and reports whether this call stopped it before it fired.
	Stop() bool
	// Reset arms the timer again for d from now, and reports whether it was armed.
	Reset(d time.Duration) bool
	// ResetAt arms the timer again for the instant at, and reports whether it was armed. An at the
	// clock has already reached fires the timer at once, as a Reset of zero or less does.
	ResetAt(at time.Time) bool
}

// Real is the wall clock: the time package's own timers and contexts.
func Real() Clock { return realClock{} }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func (realClock) NewTimer(d time.Duration) Timer { return realTimer{time.NewTimer(d)} }

func (realClock) NewTimerAt(at time.Time) Timer { return realTimer{time.NewTimer(time.Until(at))} }

func (realClock) AfterFunc(d time.Duration, f func()) Timer { return realTimer{time.AfterFunc(d, f)} }

func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (realClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

func (realClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, d, cause)
}

func (realClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return context.WithDeadline(ctx, at)
}

func (realClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return context.WithDeadlineCause(ctx, at, cause)
}

// realTimer is a time.Timer as a Timer.
type realTimer struct{ timer *time.Timer }

func (t realTimer) C() <-chan time.Time { return t.timer.C }

func (t realTimer) Stop() bool { return t.timer.Stop() }

func (t realTimer) Reset(d time.Duration) bool { return t.timer.Reset(d) }

func (t realTimer) ResetAt(at time.Time) bool { return t.timer.Reset(time.Until(at)) }

// unreported is how far off WithShownDeadline shows a deadline that ctx does not report: the
// farthest a time.Duration reaches, which no call meets.
const unreported = time.Duration(math.MaxInt64)

// WithShownDeadline is ctx as a call that refuses a context with no deadline is to see it: ctx
// itself when ctx reports a deadline, and otherwise a view of ctx that reports a deadline
// unreported off on the wall clock. nats.go refuses a flush whose context reports no deadline
// (nats.ErrNoDeadlineContext), and bounds a JetStream call on such a context by a wait of its own
// on the wall clock. Some contexts report none though they end: one that a clocktest.Fake's
// WithTimeout or WithDeadline made, which keeps its deadline to itself; a test's testwait.Context
// under -timeout 0, which has no deadline; and the life of a watcher whose create bus's
// watchWithin holds to a wait on a timer of its own, which production takes for the known-session
// store's cache watcher. Each is shown one that bounds nothing, and its own end is what ends the
// call. The real clock's timeouts report their deadline, so they never take the second branch.
//
// The view (shownContext) takes Done, Err and Value from ctx, so it ends at the moment ctx ends,
// on the goroutine that ends it: a fake's deadline context ends at the test's move of the fake,
// and so does its view. A context.WithDeadline child would end later, on a goroutine of the
// context package that watches the fake's Done, since that package cannot take the fake's context
// for one of its own; a test that reads the context right after the move would see it still live.
// The view arms nothing, so the function returned with it releases nothing.
func WithShownDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, reported := ctx.Deadline(); reported {
		return ctx, func() {}
	}
	return shownContext{Context: ctx, deadline: time.Now().Add(unreported)}, func() {}
}

// shownContext is WithShownDeadline's view of a context that reports no deadline: it reports
// deadline, and is otherwise its embedded context.
type shownContext struct {
	context.Context
	deadline time.Time
}

func (s shownContext) Deadline() (time.Time, bool) { return s.deadline, true }

// Timeouts is the part of a Clock that WithShownTimeout reads. Real, a clocktest.Fake and every
// package's narrowing of Clock that keeps WithTimeout fit it.
type Timeouts interface {
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// WithShownTimeout is c's WithTimeout of ctx and d as WithShownDeadline shows it: a context that
// ends once d has passed on c and reports a deadline a call such as nats.go's can read, with one
// function that releases the clock's deadline. On the real clock it is c's own context, which
// reports its deadline; on a clocktest.Fake it ends only where the test moves the fake past d, at
// that move.
func WithShownTimeout(c Timeouts, ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	clocked, cancel := c.WithTimeout(ctx, d)
	shown, _ := WithShownDeadline(clocked) // the view arms nothing, so its function releases nothing
	return shown, cancel
}
