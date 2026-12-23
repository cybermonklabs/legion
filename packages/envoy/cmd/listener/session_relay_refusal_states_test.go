package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A message on a followed topic that is refused -- its delivery mode cannot be read, which any
// publisher can send -- is reported exactly once for the session it was refused for, whatever
// that session's entry said when the fan-out judged it, and the session's later messages reach it
// all the same.
//
// The rows are the three entry states a refusal is judged against. A session's relay publishes
// every frame it pulls and judges none of them (sessionRelays.relayNATS), and the plugin drops a
// frame whose delivery mode it cannot read without a word, so a refusal nobody reports is a
// refusal nobody hears: the fan-out reports each of these itself (fanoutDelivery). What differs
// between the rows is only whether it also records the attempt, which is what makes an identical
// redelivery inside the window a dedupe skip rather than a second exception: it records one where
// its own resolution succeeded and it is the path that would deliver the message, and none where
// the resolution failed or the session's own consumer holds the message (fanoutRefusalOutcome).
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
			if got := rig.harness.config.attemptCache.Seen(unreadable.DedupeKey, relayed); got != tc.wantAttempt {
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

			rig.relays.setOwned(true)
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
