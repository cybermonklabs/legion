package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// The durable matches a stored message's subject against this machine's interests (the registry's
// subject index) before it decodes the message, and acknowledges at once one no session needs from
// it: on a subject nobody here follows, on one only a session whose own consumer holds the message
// follows (counted as its skipped delivery), or on the agent subject of another listener's session.
// A followed subject whose session the durable path must still deliver to, and the agent subject
// of a session nobody has, are decoded as before. Every message here is undecodable, so a decode
// shows as the handler's decode failure.
func TestSubjectIndexAcksADurableMessageNoSessionNeedsBeforeDecodingIt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	// An interest whose session entry has lapsed: the durable cannot read a record saying the
	// session takes the message itself, so it decodes and delivers it (durableNeedsDelivery).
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
	if body := deliveredMetrics(t, harness); !strings.Contains(body, `test_messages_delivered{delivery_status="skipped"} 1`) {
		t.Fatalf("delivery metrics %s, want the relayed session's delivery skipped once", body)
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
	const sessionID, wildcard = "ses_every_envoy_lane", "notifications.envoy.>"
	row, err := json.Marshal(store.Interest{SessionID: sessionID, MachineID: harness.config.machineID, Topics: []string{wildcard}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the row: %v", err)
	}
	interests, err := harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interests.Put(sessionID, row); err != nil {
		t.Fatalf("store the row following %s: %v", wildcard, err)
	}
	waitFor(t, "the registry's copy to hold the stored row", func() bool {
		cached, ok := harness.registry.Cached(sessionID)
		return ok && slices.Contains(cached.Topics, wildcard)
	})
	decoded := func() int { return strings.Count(harness.logs.String(), "listener decode failed") }
	undecodable := []byte("not an envelope")
	lanes := bus.ListenerOwnLanes()
	if len(lanes) == 0 {
		t.Fatal("the listener owns no lane of the stream; this row has nothing to acknowledge")
	}

	for _, lane := range lanes {
		subject := lane + sessionID
		if verdict, skipped := durableNeedsDelivery(harness.config, subject, 1, false); verdict != durableAcknowledge || skipped != 0 {
			t.Errorf("durableNeedsDelivery(%s) = %v, %d; want it acknowledged (%v), counting no skipped delivery", subject, verdict, skipped, durableAcknowledge)
		}
		harness.handler(&natsgo.Msg{Subject: subject, Data: undecodable})
	}
	rate := contracts.GithubRateSubject(contracts.GithubRateScopeNone, "legion-daemon", "")
	harness.handler(&natsgo.Msg{Subject: rate, Data: undecodable})
	if got := decoded(); got != 0 {
		t.Fatalf("%d records on non-session lanes were decoded:\n%s", got, harness.logs.String())
	}
	harness.handler(&natsgo.Msg{Subject: "notifications.envoy.another", Data: undecodable})
	if got := decoded(); got != 1 {
		t.Fatalf("a subject the row matches was decoded %d times, want once: the row never reached the decode path", got)
	}
}
