package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

// End to end on one NATS server with the relay running as main runs it: a session that registers
// with its consumer and its relay subscription reads connected; the same session, after a clean
// stop, reads stopped with its record's last_seen rather than the 404 that would tell its sender
// to route around it; and the message stored while it was stopped reaches it exactly once when it
// registers again under the same id. The clean stop deletes the session's consumer after it
// answers, recording where the consumer stopped, and the registration that follows makes the
// consumer again from that resume point (sessionDelivery.deleteAfterAnswer).
//
// The "exactly once" is read from the server rather than waited out: a relay that handed the frame
// over without acknowledging it would leave the message pending on the consumer, and the server
// would deliver it again once the consumer's ack wait (bus.SessionConsumerAckWait, a minute) ran
// out. So the test waits for the consumer to hold nothing pending with the resumed message acked:
// the server delivers again only a message it holds pending, so an acknowledged one never comes
// back. A later marker on the session's agent subject must be the next frame, with no duplicate
// of the resumed message before it.
func TestASessionThatStopsAndResumesTakesItsMessageExactlyOnce(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	clock := &listenerClock{now: time.Now()}
	known := openKnownSessionsOn(t, rig.harness.client.Conn, clock.Now)
	rig.deps.known = known
	const sessionID = "ses_stop_and_resume"
	started := time.Now()

	first := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID, deliveryModes(map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}))

	connected := sendThroughRoutes(t, rig.mux, sessionID, map[string]any{"message": "while you are here"})
	if connected.status != http.StatusOK || connected.State != sessionStateConnected || connected.RecipientState != string(session.Live) {
		t.Fatalf("a send to the registered session: status %d, body %s; want 200 connected and live",
			connected.status, connected.raw)
	}
	if probed := first.probed.Load(); probed != 1 {
		t.Fatalf("the plugin was probed %d times, want once", probed)
	}
	frames := first.receive(t, 1)
	if frames[0].item.EventID != connected.EventID {
		t.Fatalf("the connected session took %s, want the message just sent, %s",
			frames[0].item.EventID, connected.EventID)
	}
	awaitAcked(t, rig.consumers, sessionID, frames[0].seq)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

	clock.Advance(time.Minute)
	rig.deregister(t, sessionID, "")
	first.close()
	if _, err := rig.harness.sessions.Get(sessionID); err == nil {
		t.Fatalf("%s still holds a session entry, so it did not stop", sessionID)
	}
	rig.awaitNoConsumer(t, sessionID)
	record, recorded := known.Get(sessionID)
	if !recorded {
		t.Fatalf("the clean stop left no known-session record of %s", sessionID)
	}

	stopped := sendThroughRoutes(t, rig.mux, sessionID, map[string]any{"message": "while you were away"})
	if stopped.status != http.StatusOK || stopped.State != sessionStateStopped || stopped.RecipientState != string(session.Gone) {
		t.Fatalf("a send to the stopped session: status %d, body %s; want 200 stopped and gone, never 404",
			stopped.status, stopped.raw)
	}
	if stopped.LastSeen != record.LastSeen {
		t.Fatalf("the stopped answer's last_seen = %d, want the record's %d: %s",
			stopped.LastSeen, record.LastSeen, stopped.raw)
	}

	second := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.register(t, sessionID, map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-2"}})
	resumed := second.receive(t, 1)
	if resumed[0].item.EventID != stopped.EventID {
		t.Fatalf("the resumed session took %s, want the message stored while it was stopped, %s",
			resumed[0].item.EventID, stopped.EventID)
	}

	rig.noneThroughMarker(t, second, sessionID)
	awaitAcked(t, rig.consumers, sessionID, resumed[0].seq)
	t.Logf("the stop-and-resume test took %s", time.Since(started).Round(time.Second))
}
