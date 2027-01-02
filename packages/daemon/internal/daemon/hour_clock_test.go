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

// passBeyond moves the clock a millisecond past at and a second, unless it stands there already, and fires no timer.
// It reports whether the clock moved.
func (c *hourClock) passBeyond(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().Add(c.shift)
	if now.After(at.Add(time.Second)) {
		return false
	}
	c.shift += at.Add(time.Second).Sub(now) + time.Millisecond
	return true
}

func (c *hourClock) passTheHold(until time.Time) {
	c.mu.Lock()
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

func countOnlyPassesFrom(timer *owedPassTimer, now time.Time) {
	timer.mu.Lock()
	timer.cycle, timer.sum = append(timer.cycle[:0], now), 0
	timer.mu.Unlock()
	timer.wake()
}
