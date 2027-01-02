package daemon

import (
	"context"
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

func (c *hourClock) passTheHold(until time.Time) {
	c.mu.Lock()
	c.shiftPast(until)
	var due []*hourTimer
	for _, t := range c.timers {
		if !t.stopped && !t.due.Before(until) && t.due.Before(until.Add(time.Second)) {
			t.stopped = true
			due = append(due, t)
		}
	}
	c.mu.Unlock()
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
