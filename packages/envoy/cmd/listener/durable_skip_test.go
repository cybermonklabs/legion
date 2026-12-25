package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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

// A private project wake (bus.PrivateLegionWakeSubjects) is a reader's own lane: the durable
// acknowledges it before it decodes it, even under a stored row that names it, and the session
// the row names never receives it. The session here registers with its own consumer following a
// Dispatch topic; its row is then stored again naming the private wake too, as a registration
// refuses to. The control is a message on the followed topic: the durable reads the same row for
// it (one delivery skipped, the session's consumer holds it), and the session receives it, by its
// event id, through its consumer. The private wake is stored first, so a consumer that captured it
// would hand it over before the control. A shared wake cannot be that control: every wake subject
// is under a private stream subject (notifications.legion.>) that no session may follow. It
// catches a durable that decodes each message before its verdict (storedEnvelopeDecoded counts
// the decodes).
func TestTheListenerDurableDoesNotReceivePrivateProjectWakes(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID, private = "ses_private_wake_filter", "private.ACME.notifications.legion.acme.wake"
	const followed = "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	if !bus.StreamCaptures(private) {
		t.Fatalf("the stream does not carry %s, so no copy of it reaches the durable and this test proves nothing", private)
	}
	if !bus.IsReaderOwnLane(private) {
		t.Fatalf("%s is not a lane the stream carries for another reader, so the durable takes it for the fan-out", private)
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	row, _, err := rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	row.MachineID = rig.harness.config.machineID
	row.Topics = append(row.Topics, private)
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", sessionID, err)
	}
	interests, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := interests.Put(sessionID, value); err != nil {
		t.Fatalf("store %s's row following %s and %s: %v", sessionID, private, followed, err)
	}
	waitFor(t, "the registry's copy to hold the stored row", func() bool {
		cached, ok := rig.harness.registry.Cached(sessionID)
		return ok && slices.Contains(cached.Topics, private) && slices.Contains(cached.Topics, followed)
	})

	privateWake, privateSeq := rig.storeEvent(t, private)
	control, controlSeq := rig.storeEvent(t, followed)
	decodesOfPrivate := watchStoredDecodes(t, privateWake.EventID)
	if verdict, skipped := durableNeedsDelivery(rig.harness.config, private, privateSeq, false); verdict != durableAcknowledge || skipped != 0 {
		t.Errorf("durableNeedsDelivery(%s) = %v, %d; want it acknowledged (%v), counting no skipped delivery", private, verdict, skipped, durableAcknowledge)
	}
	if verdict, skipped := durableNeedsDelivery(rig.harness.config, followed, controlSeq, false); verdict != durableAcknowledge || skipped != 1 {
		t.Fatalf("durableNeedsDelivery(%s) = %v, %d; want it acknowledged (%v) with one delivery skipped for %s's consumer: the durable never read the row", followed, verdict, skipped, durableAcknowledge, sessionID)
	}
	rig.harness.handler(&natsgo.Msg{Subject: private, Data: marshalListenerEnvelope(t, privateWake)})
	if got := decodesOfPrivate(); got != 0 {
		t.Fatalf("the durable decoded the private wake %d times, want none: it reached the listener's delivery path", got)
	}
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), control)
	requireFilters(t, rig.sessionConsumerRig, sessionID, followed)
	if got := decodesOfPrivate(); got != 0 {
		t.Fatalf("the private wake was decoded %d times by the time %s received the control, want none", got, sessionID)
	}
}

var storedDecodes = struct {
	sync.Mutex
	counts map[string]int
}{counts: map[string]int{}}

func init() {
	storedEnvelopeDecoded = func(data []byte) {
		storedDecodes.Lock()
		defer storedDecodes.Unlock()
		for marker := range storedDecodes.counts {
			if bytes.Contains(data, []byte(marker)) {
				storedDecodes.counts[marker]++
			}
		}
	}
}

func watchStoredDecodes(t *testing.T, marker string) func() int {
	t.Helper()
	storedDecodes.Lock()
	storedDecodes.counts[marker] = 0
	storedDecodes.Unlock()
	t.Cleanup(func() {
		storedDecodes.Lock()
		delete(storedDecodes.counts, marker)
		storedDecodes.Unlock()
	})
	return func() int {
		storedDecodes.Lock()
		defer storedDecodes.Unlock()
		return storedDecodes.counts[marker]
	}
}
