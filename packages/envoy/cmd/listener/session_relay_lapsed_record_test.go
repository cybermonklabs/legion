package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A relay whose session's record lapsed leaves the messages it held on the consumer that stands,
// giving none of them back, and the session is delivered them when it registers again. A record
// lapses out of the bucket at the bucket's maximum age after the last heartbeat. In a bucket whose
// age is short of the gone horizon, that is before the reaper deletes a record and its consumer
// together (session.GoneHorizon): a bucket an older build created keeps a record five minutes
// until ENVOY_SESSION_MAX_AGE raises it. The reaper judges the records the cache holds, so nothing
// takes that consumer away: a sleeping laptop's session is exactly this case. The delete of the
// record alone is what the row makes of that lapse, since the cache reports a record deleted and
// one lapsed the same way and the run's cancel reads session_gone for both.
//
// The row holds the two facts the hand-over line's second half rests on - the consumer stands
// after the hand-over, and the message the relay held reaches the session that registers again -
// against the clean stop's (TestACleanStopsRelayHandOverNeverPromisesAFurtherDelivery), where the
// stop deleted the consumer with the record and nobody is delivered them. The message comes as
// the first delivery of a consumer created again: the relay gives a session with no record nothing
// back (relayCancelReason.disowns), so the message still awaits its ack when the registration's
// relay restarts the consumer at its ack floor, which creates it again rather than keeping it
// (sessionRelays.restart). A consumer kept would deliver the message again only once its ack wait
// had passed, as its second delivery.
func TestARelayHandsOverALapsedSessionsMessagesToTheConsumerThatStands(t *testing.T) {
	t.Parallel()
	rig, sessionID, silent, stored := relayHoldingOneMessage(t, "ses_lapsed_handover_")

	// The record alone, as a lapse takes it: no clean stop and no reap, so nothing deletes the
	// session's consumer.
	if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("delete the record of %s, as the lapse of that record does: %v", sessionID, err)
	}

	requireHandOverOfAGoneSession(t, rig, sessionID, "lapsed")

	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the consumer of %s after the hand-over: %v; want it standing, which is what a lapse leaves and what holds the message the relay held", sessionID, err)
	}

	// The session registers again, as a laptop that woke registers, and is delivered the message
	// the relay held. The first stand-in's connection goes first, so the frame reaches the one
	// that returned and no other.
	silent.close()
	returned := startSessionStandIn(t, rig.url, sessionID, answerDone)
	// The registration starts a relay, whose restart at the ack floor deletes the consumer holding
	// the message, still awaiting its ack, and creates it again.
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	for {
		frame := testwait.Receive(t, "the relay frame carrying "+stored.EventID, returned.frames)
		if frame.item.EventID != stored.EventID {
			continue
		}
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Fatalf("the session that registered again was sent the message the relay held as delivery %q, want 1: the registration's restart creates the consumer again at its ack floor, and only a consumer kept would deliver it again, after its ack wait", delivered)
		}
		return
	}
}
