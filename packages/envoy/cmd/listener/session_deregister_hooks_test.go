//go:build testhooks

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestADeletedSessionsConsumerIsNotBroughtBackByTheRelaysRetry(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_deregister_retry_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	stored, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, stored)
	var run *relayRun
	withHeldRelayFrame(t, rig, frames[0], func(frame *relayFrame) { run = frame.run })

	pause := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	failed := failCreates(t, rig, sessionID, 1)
	fake.Set(pause)
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, stored)
	standIn.reply(probe[0], bus.RelayReplyReceived)
	awaitCreateFailure(t, failed)
	fake.AwaitArmedAt(t, "the relay's retry after its failed create", pause.Add(relayRetryFirst))

	rig.deregisterWithoutWaiting(t, sessionID, "")
	ctx := testwait.Context(t)
	if !rig.deps.consumers.deletes.wait(ctx) {
		t.Fatal("the consumer delete did not finish")
	}
	testwait.Receive(t, "the deregistered session's relay to end", run.done)

	_, pull, outcome := rig.relays.restart(ctx, &relayRun{sessionID: sessionID})
	if pull != nil {
		pull.Stop()
		t.Fatal("a restart after the deregistration pulled from a consumer, want none")
	}
	rig.requireNoConsumer(t, sessionID)
	if outcome != relayMissing {
		t.Fatalf("restart after deregistration returned %v, want relayMissing", outcome)
	}
}
