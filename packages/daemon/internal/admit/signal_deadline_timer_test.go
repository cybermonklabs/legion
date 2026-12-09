package admit

import (
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// handClock is a deadlineClock whose AfterFunc runs nothing by itself: it keeps each callback in
// the order armed, and the test runs each by hand (run). Its timers' Stop stops nothing, as
// a time.Timer's Stop does not stop a callback already running.
type handClock struct {
	now       time.Time
	mu        sync.Mutex
	callbacks []func()
}

func (c *handClock) Now() time.Time { return c.now }

func (c *handClock) AfterFunc(_ time.Duration, f func()) clock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.callbacks = append(c.callbacks, f)
	return handTimer{}
}

// run runs the i-th callback armed, and fails the test where none was armed.
func (c *handClock) run(t *testing.T, i int) {
	c.mu.Lock()
	armed := len(c.callbacks)
	var f func()
	if i < armed {
		f = c.callbacks[i]
	}
	c.mu.Unlock()
	if f == nil {
		t.Errorf("the timer armed %d callbacks, want a %d-th", armed, i+1)
		return
	}
	f()
}

// handTimer is a handClock's timer.
type handTimer struct{}

func (handTimer) C() <-chan time.Time      { return nil }
func (handTimer) Stop() bool               { return false }
func (handTimer) Reset(time.Duration) bool { return false }

// The timer of the project's one deadline fires the newest deadline armed. The callback of
// deadline F has checked that F is still the one armed, and before it fires F, an event arms
// F+1, due at once, and F+1's callback runs. The fire keeps only the last deadline it is handed,
// as the daemon's one slot does (signalDeadlineDue), so it must end with F+1: F's firing coming
// after F+1's would leave a stale firing in the slot, which runs no pass, and F+1 never fired.
// F's fire waits up to a second for F+1 to be armed and fired: a timer whose check and firing are
// one step lets no Arm in until F's fire returns, so F+1 is armed and fires after it.
func TestSignalDeadlineTimerFiresTheNewerDeadlineArmedAsAnOlderOneFires(t *testing.T) {
	t.Parallel()
	hand := &handClock{now: fixedNow}
	older := record.SignalDeadline{Due: fixedNow, Set: true, Fence: 4}
	newer := record.SignalDeadline{Due: fixedNow, Set: true, Fence: 5}
	var mu sync.Mutex
	var slot record.SignalDeadline
	newerFired := make(chan struct{})
	var timer *DeadlineTimer
	timer = newDeadlineTimer(hand, func(deadline record.SignalDeadline) {
		if deadline == older {
			go func() {
				defer close(newerFired)
				timer.Arm(newer)
				hand.run(t, 1)
			}()
			select {
			case <-newerFired:
			case <-time.After(time.Second):
			}
		}
		mu.Lock()
		defer mu.Unlock()
		slot = deadline
	})
	timer.Arm(older)
	hand.run(t, 0)
	select {
	case <-newerFired:
	case <-time.After(10 * time.Second):
		t.Fatal("the newer deadline was not armed and fired within 10s of the older one's firing")
	}
	mu.Lock()
	defer mu.Unlock()
	if slot != newer {
		t.Errorf("the fire's slot holds %+v, want the newer deadline %+v: the older one's firing took its place", slot, newer)
	}
}
