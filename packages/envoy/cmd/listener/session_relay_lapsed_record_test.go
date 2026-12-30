package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARelayHandsOverALapsedSessionsMessagesToTheConsumerThatStands(t *testing.T) {
	t.Parallel()
	rig, sessionID, silent, stored := relayHoldingOneMessage(t, "ses_lapsed_handover_")

	if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("delete the record of %s, as the lapse of that record does: %v", sessionID, err)
	}

	requireHandOverOfAGoneSession(t, rig, sessionID, "lapsed")

	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the consumer of %s after the hand-over: %v; want it standing, which is what a lapse leaves and what holds the message the relay held", sessionID, err)
	}

	silent.close()
	returned := startSessionStandIn(t, rig.url, sessionID, answerDone)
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
