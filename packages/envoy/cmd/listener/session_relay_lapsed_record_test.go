package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARelayHandsOverALapsedSessionsMessagesToTheConsumerThatStands(t *testing.T) {
	t.Parallel()
	rig, sessionID, silent, stored := relayHoldingOneMessage(t, "ses_lapsed_handover_")

	if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("delete the record of %s, as the lapse of that record does: %v", sessionID, err)
	}

	requireHandOverOfAGoneSession(t, rig, sessionID, "lapsed")

	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the consumer of %s after the hand-over: %v; want it standing, which is what a lapse leaves and what holds the naked message", sessionID, err)
	}

	silent.close()
	returned := startSessionStandIn(t, rig.url, sessionID, answerDone)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	requireFrames(t, returned.collect(t, 1, 20*time.Second), stored)
	rig.noneThroughMarker(t, returned, sessionID)
}
