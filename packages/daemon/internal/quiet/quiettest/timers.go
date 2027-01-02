// Package quiettest holds what tests of the quiet decision play: its timers and the agents' launchers.
package quiettest

import (
	"sync"
	"time"
)

// ManualTimers are Timers that fire only when a test moves their clock, each in its own turn and in the order of
// their time. A test's quiet period then passes without a wait.
type ManualTimers struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*manualTimer
}

// Start is the time of the clock before any Advance.
var Start = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

// Now is the time of the timers' clock: Start moved by each Advance.
func (m *ManualTimers) Now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Start.Add(m.now)
}

type manualTimer struct {
	at             time.Duration
	f              func()
	stopped, fired bool
}

func (m *ManualTimers) AfterFunc(d time.Duration, f func()) func() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &manualTimer{at: m.now + d, f: f}
	m.timers = append(m.timers, t)
	return func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		stopped := !t.fired && !t.stopped
		t.stopped = true
		return stopped
	}
}

// Advance moves the clock by d. It runs each timer that is due, and returns once each has returned.
func (m *ManualTimers) Advance(d time.Duration) {
	m.mu.Lock()
	target := m.now + d
	m.mu.Unlock()
	for {
		m.mu.Lock()
		var next *manualTimer
		for _, t := range m.timers {
			if !t.fired && !t.stopped && t.at <= target && (next == nil || t.at < next.at) {
				next = t
			}
		}
		if next == nil {
			m.now = target
			m.mu.Unlock()
			return
		}
		m.now, next.fired = next.at, true
		m.mu.Unlock()
		next.f()
	}
}

// Armed is how many timers wait to fire.
func (m *ManualTimers) Armed() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	armed := 0
	for _, t := range m.timers {
		if !t.fired && !t.stopped {
			armed++
		}
	}
	return armed
}
