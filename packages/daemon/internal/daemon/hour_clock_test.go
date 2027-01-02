package daemon

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type hourClock struct {
	mu     sync.Mutex
	shift  time.Duration
	timers []*hourTimer
}

type hourTimer struct {
	clock   *hourClock
	due     time.Time
	f       func()
	stopped bool
}

func (t *hourTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	was := !t.stopped
	t.stopped = true
	return was
}

func (c *hourClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.shift)
}

func (c *hourClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return c.At(c.Now().Add(d), f)
}

func (c *hourClock) At(due time.Time, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	armed := c.timers[:0]
	for _, t := range c.timers {
		if !t.stopped {
			armed = append(armed, t)
		}
	}
	timer := &hourTimer{clock: c, due: due, f: f}
	c.timers = append(armed, timer)
	return timer
}

func (c *hourClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func (c *hourClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shift += d
}

func (c *hourClock) passBeyond(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now().Add(c.shift); !now.After(at.Add(time.Second)) {
		c.shift += at.Add(time.Second).Sub(now) + time.Millisecond
	}
}

func (c *hourClock) passTheHold(until time.Time) {
	c.mu.Lock()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
	c.shiftPast(until)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	var due []*hourTimer
	for _, t := range c.timers {
		if !t.stopped && !t.due.Before(until) && t.due.Before(until.Add(time.Minute)) {
			due = append(due, t)
		}
	}
	slices.SortFunc(due, func(a, b *hourTimer) int { return cmp.Compare(a.due.UnixNano(), b.due.UnixNano()) })
	ends := until
	if len(due) > 0 {
		ends = due[0].due
	}
	due = slices.DeleteFunc(due, func(t *hourTimer) bool { return !t.due.Before(ends.Add(time.Second)) })
	for _, t := range due {
		t.stopped = true
	}
	c.mu.Unlock()
	c.passBeyond(ends)
	for _, t := range due {
		t.f()
	}
}

// passTo moves the clock past until, as passTheHold does, and fires no timer. It reports whether the clock moved.
func (c *hourClock) passTo(until time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shiftPast(until)
}

// shiftPast moves the clock a millisecond past until and a second, unless it stands there already, and reports
// whether it moved. c.mu is held.
func (c *hourClock) shiftPast(until time.Time) bool {
	now := time.Now().Add(c.shift)
	if now.After(until.Add(time.Second)) {
		return false
	}
	c.shift += until.Add(time.Second).Sub(now) + time.Millisecond
	return true
}
