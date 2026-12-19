package supervise

import (
	"reflect"
	"testing"
	"time"
)

func TestR1SupervisionStop(t *testing.T) {
	for _, state := range []ClaimState{StateShimConnected, StateRegistered, StateWorking} {
		t.Run(string(state), func(t *testing.T) {
			h := r1LeaseHarness(t)
			h.reach(state)
			kind := TimerRegistration
			if state == StateWorking {
				kind = TimerContactLease
			}
			queued := r1Timer(t, h.m, kind)
			before := h.claim()
			calls, writes := len(h.rt.Methods()), len(h.store.history())
			h.shutdown()
			h.m.Wait()
			h.must(queued)
			h.m.mu.Lock()
			h.m.arm(kind, time.Second, "")
			h.m.mu.Unlock()
			h.advance(2 * time.Hour)
			if len(h.rt.Methods()) != calls || len(h.store.history()) != writes || !reflect.DeepEqual(before, h.claim()) {
				t.Fatal("a callback queued before shutdown, or armed during drain, acted after cancellation")
			}
			if h.clock.Live() != 0 {
				t.Fatal("shutdown retained a timer")
			}
		})
	}
}
