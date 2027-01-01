package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARefusalIsReportedOnceWhateverTheSessionsEntrySaid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		beforeTheRefusal func(t *testing.T, rig *relayRig, sessionID string)
		registersAgain   bool
		wantAttempt      bool
	}{
		{
			name: "a session on consumer delivery",
		},
		{
			name: "a session whose entry has lapsed and that registers again",
			beforeTheRefusal: func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				if err := rig.harness.sessions.Delete(context.Background(), sessionID); err != nil {
					t.Fatalf("delete the entry of %s: %v", sessionID, err)
				}
			},
			registersAgain: true,
		},
		{
			name: "a session whose entry the previous build left on the core path",
			beforeTheRefusal: func(t *testing.T, rig *relayRig, sessionID string) {
				t.Helper()
				if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine"}); err != nil {
					t.Fatalf("write the entry the previous build left for %s on the core path: %v", sessionID, err)
				}
			},
			registersAgain: true,
			wantAttempt:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			relayed := "ses_refused_state_" + id.New()
			topic := "notifications.github.acme.refused-state-" + id.New() + ".mention"
			exceptions := subscribeExceptionFrames(t, rig.harness.client, bus.ExceptionTopicPrefix+topic)

			standIn := startSessionStandIn(t, rig.url, relayed, answerDone)
			registration := consumerRegistration(relayed, "epoch-1", topic)
			rig.subscribe(t, registration)
			if entry := rig.entry(t, relayed); entry.Delivery != session.DeliveryConsumer {
				t.Fatalf("the entry of %s records delivery %q, want the consumer's", relayed, entry.Delivery)
			}
			keepTheDurableReading(t, rig, topic)
			durable := "listener-refused-state-" + id.New()
			bindTestDurable(t, rig, durable, topic)
			if tc.beforeTheRefusal != nil {
				tc.beforeTheRefusal(t, rig, relayed)
			}

			unreadable := listenerTestEnvelope(topic, "refused-state-"+id.New())
			unreadable.Payload = `{"delivery":{"mode":"bogus"}}`
			first, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, unreadable))
			if err != nil {
				t.Fatalf("store the unreadable-mode message: %v", err)
			}
			awaitLogLine(t, rig, "listener delivery mode cannot be read unambiguously")
			awaitFanoutFinished(t, rig, durable, first.Sequence)
			if got := rig.harness.config.attemptCache.Seen(bus.MsgIDKey(unreadable), relayed); got != tc.wantAttempt {
				t.Fatalf("an attempt record of %s is there: %t, want %t", relayed, got, tc.wantAttempt)
			}

			if tc.registersAgain {
				rig.subscribe(t, registration)
				entry := rig.entry(t, relayed)
				if entry.Delivery != session.DeliveryConsumer || entry.ConsumerStart > first.Sequence {
					t.Fatalf("the entry of %s after it registered again records delivery %q and consumer start %d, want the consumer's and a start at or below %d",
						relayed, entry.Delivery, entry.ConsumerStart, first.Sequence)
				}
			}

			later := listenerTestEnvelope(topic, "refused-state-later-"+id.New())
			second, err := rig.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, later))
			if err != nil {
				t.Fatalf("store the later message: %v", err)
			}
			awaitFanoutFinished(t, rig, durable, second.Sequence)

			rig.relays.setOwned(endlessTerm())
			waitForRelayEvent(t, standIn, later)
			reasons := deliveryExceptionsFor(t, rig.harness.client, exceptions, topic, relayed)
			if len(reasons) != 1 || reasons[0] != "delivery_failed" {
				t.Fatalf("the exception lane of %s carried %v, want one delivery_failed for the one refused message", relayed, reasons)
			}
		})
	}
}

func waitForRelayEvent(t *testing.T, standIn *sessionStandIn, item contracts.Envelope) {
	t.Helper()
	for {
		frame := testwait.Receive(t, "the relay frame carrying "+item.EventID, standIn.frames)
		if frame.item.EventID == item.EventID {
			return
		}
	}
}

func relayFrameArrives(standIn *sessionStandIn, item contracts.Envelope, within time.Duration) bool {
	deadline := time.After(within)
	for {
		select {
		case frame := <-standIn.frames:
			if frame.item.EventID == item.EventID {
				return true
			}
		case <-deadline:
			return false
		}
	}
}
