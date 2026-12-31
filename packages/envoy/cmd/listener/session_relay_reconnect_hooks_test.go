//go:build testhooks

package main

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAMessageAnEndedListenerPulledDuringTheRestartComesAsAFirstDelivery(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_pulled_during_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	late := listenerTestEnvelope(topic, "relay-test-late")
	lateData := marshalListenerEnvelope(t, late)
	var pulled sync.Once
	rig.deps.consumers.consumers.SetRequeueFault(func() bool {
		pulled.Do(func() {
			ack, err := rig.harness.client.JS().Publish(topic, lateData)
			if err == nil {
				err = pulledByAnEndedListener(testwait.Context(t), rig, sessionID, ack.Sequence)
			}
			if err != nil {
				t.Error(err)
			}
		})
		return false
	})
	rig.relays.setOwned(true)
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, held, late)
	for _, frame := range frames {
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Errorf("the message at %d, which no session was shown, came with %s %q, want 1", frame.seq, bus.RelayHeaderDelivered, delivered)
		}
	}
}

func TestARelayRestartsAgainWhenTheServerPutNoUnconfirmedMessageBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_put_back_late_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { return asked.Add(1) == 1 })
	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the message back, want 2: the first put nothing back, so only a second brings the message before the ack wait of %s has passed", times, bus.SessionConsumerAckWait)
	}
}
