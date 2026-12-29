package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A held session that goes leaves the set at the next re-check, though its row is still missing:
// a gone session has no delivery to hold, and the reaper takes its consumer.
func TestTheRecheckDropsAHeldSessionThatIsGone(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	const sessionID = "ses_held_recheck_gone"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", heldFollowed))
	if err := interestBucket(t, rig.sessionConsumerRig).Delete(sessionID); err != nil {
		t.Fatalf("delete %s's interest row: %v", sessionID, err)
	}
	if _, pull, _ := rig.relays.restart(testwait.Context(t), &relayRun{sessionID: sessionID}); pull != nil {
		pull.Stop()
	}
	delivery := rig.deps.consumers
	if held := delivery.rowsHeld.count(); held != 1 {
		t.Fatalf("the listener holds %d sessions after the held restart, want 1", held)
	}

	sessions, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's session record: %v", sessionID, err)
	}
	testwait.Eventually(t, "the session cache to read "+sessionID+" gone", func() bool {
		_, state := rig.harness.sessions.Lookup(sessionID)
		return state == session.Gone
	})
	delivery.recheckHeldRows(testwait.Context(t), rig.harness.registry, rig.harness.sessions)
	if held := delivery.rowsHeld.count(); held != 0 {
		t.Errorf("the re-check of a gone session left %d held, want none", held)
	}
}
