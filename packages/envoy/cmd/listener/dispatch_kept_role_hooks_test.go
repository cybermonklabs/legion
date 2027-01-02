//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// With a receipt store that holds no receipt of it, an unread controller feed past its keep window
// still reaches the next holder. Without a receipt store the takeover leaves such a feed as main's
// takeover does (TestWithNoReceiptStoreAControllerTakeoverSendsNoFeedPastItsKeepWindowAgain).
func TestAnUnreadControllerFeedSurvivesTakeoverAfterTheKeepWindow(t *testing.T) {
	t.Parallel()
	t.Run("known read floor", func(t *testing.T) {
		t.Parallel()
		testUnreadControllerFeedTakeover(t, false)
	})
	t.Run("no read floor and older than the fallback window", func(t *testing.T) {
		t.Parallel()
		testUnreadControllerFeedTakeover(t, true)
	})
}

func testUnreadControllerFeedTakeover(t *testing.T, removeFloor bool) {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	client := harness.client
	if _, err := client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	}); err != nil {
		t.Fatalf("provision the controller feed receipt stream: %v", err)
	}
	deps := harness.publishDeps(t)
	deps.consumers = setupSessionConsumers(t, client)
	listenerClock := &stateClock{}
	deps.delivery.now = listenerClock.Now
	ctx := testwait.Context(t)
	const role, previous, successor = "legion-tt-controller", "ses_old_feed_controller", "ses_new_feed_controller"
	subscribe := subscribeHandler(deps, "test-machine", logging.New("test"))
	claim := roleSetHandler(deps, "test-machine", logging.New("test"))
	registerThrough(t, subscribe, previous, "old-feed-controller")
	grantRoleClaim(t, claim, previous, role, "old-feed-controller", false)
	awaitKeptHandoversIdle(t, deps.delivery, role)

	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, "TT-1", role)
	event := outboxEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: "New issue"}},
			Text:    "Created TT-1: New issue",
		},
	})
	stopPublisher := runOutboxWithRoleWake(t, harness, database, broker, harness.client, nil, true)
	testwait.Eventually(t, "Dispatch to record the feed as published to its original holder", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	original, err := client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(previous))
	if err != nil {
		t.Fatalf("read the predecessor's stored feed: %v", err)
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	var feed contracts.Envelope
	if err := json.Unmarshal(original.Data, &feed); err != nil || feed.EventID != key ||
		feed.SourceEventID != fmt.Sprint(event.ID) || feed.Topic != subjectnamestest.RoleTopic(role) {
		t.Fatalf("predecessor's frame at %d = %s (%v), want feed %s for %s", original.Sequence, original.Data, err, key, role)
	}
	floor, known, err := client.SessionReadFloor(ctx, previous)
	if err != nil || !known || floor >= original.Sequence {
		t.Fatalf("predecessor's read floor = %d (known=%v, error=%v), want a known floor below the unread feed at %d", floor, known, err, original.Sequence)
	}
	assertNothingKept(t, client, role)
	expirySubject := bus.KeptExpiredSubject(role)
	if notice, err := client.LastStoredMessage(ctx, expirySubject); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("role's expiry lane before takeover = %+v (%v), want no recovery notice", notice, err)
	}
	stopPublisher()
	wait := bus.KeptCopyWindow(original, listenerRoleKeepWindow) + time.Minute
	if removeFloor {
		consumer, _ := bus.SessionConsumerName(previous)
		if err := client.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
			t.Fatalf("remove the predecessor's consumer without a resume record: %v", err)
		}
		if floor, known, err := client.SessionReadFloor(ctx, previous); err != nil || known {
			t.Fatalf("predecessor's read floor after the consumer was removed = %d (known=%v, error=%v), want no floor", floor, known, err)
		}
		wait = maxRoleKeepWindow + time.Minute
	}

	harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	registerThrough(t, subscribe, successor, "new-feed-controller")
	listenerClock.advance(original.Time.Add(wait).Sub(listenerClock.Now()))
	listenerClock.hold()
	grantRoleClaim(t, claim, successor, role, "new-feed-controller", false)
	awaitKeptHandoversIdle(t, deps.delivery, role)
	if removeFloor {
		testwait.Returns(t, "the sweep to resume takeover with no read floor", func() {
			sweepPassEnded(ctx, *deps.delivery, newKeptRoleSweep())
		})
	}

	records, err := client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 || records[0].Record.Previous != previous {
		t.Fatalf("takeover records = %+v (%v), want one created by the claim from %s", records, err, previous)
	}
	age := time.UnixMilli(records[0].Record.ClaimedAt).Sub(original.Time)
	if age <= bus.KeptCopyWindow(original, listenerRoleKeepWindow) {
		t.Fatalf("predecessor's feed was %s old at takeover, want older than its %s keep window", age, bus.KeptCopyWindow(original, listenerRoleKeepWindow))
	}
	if removeFloor && age <= maxRoleKeepWindow {
		t.Fatalf("predecessor's feed was %s old at takeover, want older than the %s fallback", age, maxRoleKeepWindow)
	}

	storedNotice, err := client.LastStoredMessage(ctx, expirySubject)
	if err != nil {
		t.Fatalf("takeover of %s after %s (unread sequence %d, scan next %d) produced no persisted recovery notice: %v",
			key, age, original.Sequence, records[0].Record.Next, err)
	}
	var notice bus.KeptCopyExpiry
	if err := json.Unmarshal(storedNotice.Data, &notice); err != nil ||
		notice.EventID != key || notice.SourceEventID != feed.SourceEventID || notice.Role != role ||
		notice.KeptAt != bus.KeptCopyStart(original).UnixMilli() || notice.DroppedAt <= bus.KeptCopyDeadline(original, listenerRoleKeepWindow).UnixMilli() {
		t.Fatalf("recovery notice = %s (%v), want the notice for feed %s and role %s", storedNotice.Data, err, key, role)
	}
	if refusal, err := outbox.ExpiryNoticeRefusal(ctx, client, storedNotice); err != nil || refusal != "" {
		t.Fatalf("Dispatch could not recover feed %s from the listener's notice: %q (%v)", key, refusal, err)
	}

	runOutbox(t, harness, database, broker)
	testwait.Eventually(t, "the new Dispatch worker to forward the recovered controller feed", func() bool {
		var forwarded bool
		if err := database.Pool.QueryRow(ctx, `
			select exists(select from outbox_role_copy_expiries
				where event_id = $1 and role = $2 and copy_sequence = $3
				  and outcome = 'forwarded' and settled_at is not null)
		`, event.ID, role, notice.Sequence).Scan(&forwarded); err != nil {
			t.Fatalf("read the new worker's recorded expiry outcome: %v", err)
		}
		return forwarded
	})
	deliveries := storedEnvelopesFrom(t, ctx, client, contracts.LegacyAgentSubject(successor), 1)
	recovered := 0
	for _, delivery := range deliveries {
		if got := delivery.item; got.EventID == key {
			recovered++
			if got.SourceEventID != feed.SourceEventID || got.Topic != feed.Topic || got.Payload != feed.Payload {
				t.Errorf("successor's copy = %+v, want the original feed %+v", got, feed)
			}
		}
	}
	if recovered != 1 {
		t.Fatalf("successor's subject holds %d copies of %s, want one", recovered, key)
	}
}
