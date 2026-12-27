package catchup

import (
	"context"
	"testing"
	"time"
)

type stillClock time.Duration

func (c stillClock) Now() time.Duration { return time.Duration(c) }

func (c stillClock) After(time.Duration) <-chan struct{} { return make(chan struct{}) }

// A turn that cannot read or write a slot, while the replica serves nothing or holds no pinned
// connection, leaves out of its wait the take round's second read and each waiting slot's write
// that are already due, so the loop does not turn again at once: it waits for a write due later,
// or else for the next renewal.
func TestATurnThatCannotWriteWaitsPastWhatIsAlreadyDue(t *testing.T) {
	const now = time.Minute
	for _, row := range []struct {
		name    string
		serving bool
		later   bool
		want    time.Duration
	}{
		{"serving nothing", false, false, slotRenewal},
		{"serving nothing, a write due later", false, true, 2 * time.Second},
		{"no pinned connection", true, false, slotRenewal},
		{"no pinned connection, a write due later", true, true, 2 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &Service{}
			s.gate.registered = row.serving
			r := newRateSlots(s, stillClock(now))
			r.round = &takeRound{due: now - time.Second}
			r.slots[0] = rateSlot{phase: slotAfterRead, due: now - time.Second}
			r.slots[1] = rateSlot{phase: slotAfterCreate, due: now}
			if row.later {
				r.slots[2] = rateSlot{phase: slotAfterRead, due: now + 2*time.Second}
			}
			if wait := r.turn(context.Background()); wait != row.want {
				t.Errorf("the turn waits %s, want %s", wait, row.want)
			}
		})
	}
}
