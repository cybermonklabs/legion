package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The host confirms the notice at its first registration after it, so no confirmation is lost. With relayed, the
// session's relay starts between the two, while the session may not read one of the two losses.
func TestTesterARepeatWithNoLostConfirmation(t *testing.T) {
	t.Parallel()
	for _, relayed := range []bool{false, true} {
		name := "no relay start between"
		if relayed {
			name = "a relay start between"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			access, rig := privateExpiryRig(t)
			back := expiryReturn{resume: &rig.resume}
			open, private := rig.storeProjectMail(t, "INFRA"), rig.storeProjectMail(t, "PRIV")
			rig.pass(t, walkedAge)
			rig.ageOut(t, private)
			told := rig.requireLoss(t, "with both permitted", back, open)
			t.Logf("RESULT first notice %+v names %v; lost %d (INFRA) and %d (PRIV)", *told, rig.reported(t, rig.sessionID, *told), open, private)
			access.makePrivate(t, "PRIV")
			if relayed {
				next := rig.store(t, rig.inbox())
				standIn := rig.attach(t, answerDone)
				if got := rig.finish(t, standIn); got != next {
					t.Fatalf("the relay delivered %d, want %d", got, next)
				}
				rig.relays.setOwned(false)
				testwait.Eventually(t, "the listener's relays to end", func() bool {
					rig.relays.runs.mu.Lock()
					defer rig.relays.runs.mu.Unlock()
					return rig.relays.runs.n == 0
				})
				standIn.close()
				back.resume = &next
			}
			t.Logf("RESULT before the confirmation the notice names %v", rig.reported(t, rig.sessionID, *told))
			rig.requireNoLoss(t, "at the first registration after the notice, which confirms it", back.confirming(told))
			access.makePublic(t, "PRIV")
			back.confirms = true
			answer := rig.comeBack(t, back)
			t.Logf("RESULT with PRIV back: told again %t", answer.gap)
			if answer.gap {
				t.Errorf("the host confirmed the notice at once, and with PRIV back it is told again: %v", rig.reported(t, rig.sessionID, *answer.key))
			}
		})
	}
}

