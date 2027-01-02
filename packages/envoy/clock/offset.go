package clock

import (
	"context"
	"time"
)

// Offset answers c with every moment moved by by: Now is c's now plus by, and a timer, a reset or a
// deadline set at a moment ends when that shifted now reaches it. A wait of a duration runs on c
// unchanged, so waits, leases and time limits keep their length. The times a timer's channel sends
// are c's own. A by of zero answers c itself.
func Offset(c Clock, by time.Duration) Clock {
	if by == 0 {
		return c
	}
	return offsetClock{c: c, by: by}
}

type offsetClock struct {
	c  Clock
	by time.Duration
}

func (o offsetClock) Now() time.Time { return o.c.Now().Add(o.by) }

func (o offsetClock) After(d time.Duration) <-chan time.Time { return o.c.After(d) }

func (o offsetClock) NewTimer(d time.Duration) Timer {
	return offsetTimer{t: o.c.NewTimer(d), by: o.by}
}

func (o offsetClock) NewTimerAt(at time.Time) Timer {
	return offsetTimer{t: o.c.NewTimerAt(at.Add(-o.by)), by: o.by}
}

func (o offsetClock) AfterFunc(d time.Duration, f func()) Timer {
	return offsetTimer{t: o.c.AfterFunc(d, f), by: o.by}
}

func (o offsetClock) Sleep(ctx context.Context, d time.Duration) error { return o.c.Sleep(ctx, d) }

func (o offsetClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return o.c.WithTimeout(ctx, d)
}

func (o offsetClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	return o.c.WithTimeoutCause(ctx, d, cause)
}

func (o offsetClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return o.c.WithDeadline(ctx, at.Add(-o.by))
}

func (o offsetClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return o.c.WithDeadlineCause(ctx, at.Add(-o.by), cause)
}

type offsetTimer struct {
	t  Timer
	by time.Duration
}

func (o offsetTimer) C() <-chan time.Time { return o.t.C() }

func (o offsetTimer) Stop() bool { return o.t.Stop() }

func (o offsetTimer) Reset(d time.Duration) bool { return o.t.Reset(d) }

func (o offsetTimer) ResetAt(at time.Time) bool { return o.t.ResetAt(at.Add(-o.by)) }
