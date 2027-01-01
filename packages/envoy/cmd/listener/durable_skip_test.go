package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestSubjectIndexAcksADurableMessageNoSessionNeedsBeforeDecodingIt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_followed", MachineID: "test-machine"}, []string{"notifications.dispatch.issue.FOLLOWED-1.>"}); err != nil {
		t.Fatalf("register the followed session's interest: %v", err)
	}
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_relayed", MachineID: "test-machine"}, []string{"notifications.dispatch.issue.SELF-1.*"}); err != nil {
		t.Fatalf("register the relayed session's interest: %v", err)
	}
	if err := harness.sessions.Put("ses_relayed", session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
		t.Fatalf("register the relayed session: %v", err)
	}
	if _, err := harness.registry.Upsert(store.Interest{SessionID: "ses_elsewhere", MachineID: "other-machine"}, []string{contracts.LegacyAgentSubject("ses_elsewhere")}); err != nil {
		t.Fatalf("register another listener's session: %v", err)
	}
	if err := harness.sessions.Put("ses_elsewhere", session.SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Delivery: session.DeliveryConsumer, Epoch: "e"}); err != nil {
		t.Fatalf("register the live session of another listener: %v", err)
	}
	decoded := func() int { return strings.Count(harness.logs.String(), "listener decode failed") }
	undecodable := []byte("not an envelope")

	for _, subject := range []string{
		"notifications.dispatch.issue.OTHER-1.comment",
		"notifications.dispatch.issue.SELF-1.comment",
		contracts.LegacyAgentSubject("ses_elsewhere"),
	} {
		harness.handler(&natsgo.Msg{Subject: subject, Data: undecodable})
		if decoded() != 0 {
			t.Fatalf("a message on %s, which no session here needs from the durable, was decoded", subject)
		}
	}
	if body := deliveredMetrics(t, harness); !strings.Contains(body, `test_messages_delivered{delivery_status="skipped"} 2`) {
		t.Fatalf("delivery metrics %s, want one skip each for the relayed session and the other listener's live session", body)
	}

	for want, subject := range []string{
		"notifications.dispatch.issue.FOLLOWED-1.comment",
		contracts.LegacyAgentSubject("ses_absent"),
	} {
		harness.handler(&natsgo.Msg{Subject: subject, Data: undecodable})
		if decoded() != want+1 {
			t.Fatalf("a message on %s, which the durable path delivers, was not decoded", subject)
		}
	}
}

// Every lane the stream carries for the listener itself (bus.ListenerOwnLanes) - the kept role
// copies and their drain cursors, where each deleted session consumer stopped, and each role a
// session took over - holds records no session takes, and the durable takes them all, since its
// filter is every subject the stream stores (consumerFilterAll). So it acknowledges a record on any
// of those lanes before it decodes it, and counts no skipped delivery, whatever interest row
// matches the subject: here a row that follows every topic under notifications.envoy., whose
// session has no entry, stored in the bucket as an earlier build or another writer could store it
// (a registration of this build takes no such topic), which sends any other subject it matches to
// the decode path and its ERROR. The rows are the lanes themselves, so a lane the stream gains is
// covered here. Another subject the row matches is decoded, the control that the row reaches the
// decode path at all.
func TestTheDurableAcknowledgesARecordOnEveryLaneOfTheListenersOwnUndecoded(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const sessionID = "ses_every_envoy_lane"
	putWakeFollower(t, harness, sessionID, "notifications.envoy.>", false)
	lanes := bus.ListenerOwnLanes()
	if len(lanes) == 0 {
		t.Fatal("the listener owns no lane of the stream; this row has nothing to acknowledge")
	}
	subjects := []string{contracts.GithubRateSubject(contracts.GithubRateScopeNone, "legion-daemon", "")}
	for _, lane := range lanes {
		subjects = append(subjects, lane+sessionID)
	}
	requireAcknowledgedUndecoded(t, harness, subjects...)
	harness.handler(&natsgo.Msg{Subject: "notifications.envoy.another", Data: []byte("not an envelope")})
	if got := decodeFailures(harness); got != 1 {
		t.Fatalf("a subject the row matches was decoded %d times, want once: the row never reached the decode path", got)
	}
}

func decodeFailures(harness listenerDeliveryHarness) int {
	return strings.Count(harness.logs.String(), "listener decode failed")
}

func requireAcknowledgedUndecoded(t *testing.T, harness listenerDeliveryHarness, subjects ...string) {
	t.Helper()
	const consumer = "listener-undecoded-records"
	acks := watchHarnessAcks(t)
	subscription, err := startListenerSubscription(t.Context(), harness.client, consumer, harness.handler, nil)
	if err != nil {
		t.Fatalf("start the durable: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	for _, subject := range subjects {
		stored, err := harness.client.JS().Publish(subject, []byte("not an envelope"), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store a record on %s: %v", subject, err)
		}
		if answer := acks.answer(t, consumer, stored.Sequence, 1); !answer.acknowledged() {
			t.Errorf("the durable answered %s to the record on %s, want an acknowledgement", answer, subject)
		}
	}
	if got := decodeFailures(harness); got != 0 {
		t.Errorf("%d records that no session takes were decoded:\n%s", got, harness.logs.String())
	}
	if got := counterValue(t, metricsBody(t, harness), deliveredSeries("skipped")); got > 0 {
		t.Errorf("%d records that no session takes were counted as skipped deliveries, want none", got)
	}
}
