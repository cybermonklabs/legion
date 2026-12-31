package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	markedExpiryTestStream   = "DISPATCH_MARKED_EXPIRIES"
	markedExpiryTestSubject  = "envoy.dispatch.marked-expiry.v1"
	markedExpiryTestConsumer = "dispatch-marked-expiries"
)

func provisionMarkedExpiryTestQueue(t *testing.T, js natsgo.JetStreamContext) {
	t.Helper()
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: markedExpiryTestStream, Subjects: []string{markedExpiryTestSubject},
		Retention: natsgo.WorkQueuePolicy, Storage: natsgo.FileStorage, Discard: natsgo.DiscardNew,
		MaxMsgs: 100,
	}); err != nil {
		t.Fatalf("provision the marked expiry stream: %v", err)
	}
	if _, err := js.AddConsumer(markedExpiryTestStream, &natsgo.ConsumerConfig{
		Durable: markedExpiryTestConsumer, FilterSubject: markedExpiryTestSubject,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Second, MaxDeliver: -1,
	}); err != nil {
		t.Fatalf("provision the marked expiry consumer: %v", err)
	}
}

func parkedExpiryTestCopy(t *testing.T, rig *hourRig, role, event, holder string) (laneCopy, bus.StoredMessage) {
	t.Helper()
	rig.moveClock(0)
	key := "dispatch-" + event
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	item.EventID, item.SourceEventID, item.Source, item.DedupeKey = key, event, "dispatch", key
	// The outbox classes the role copy of a notified message with no target as routine, and the drain parks a
	// routine copy for a holder of a controller role.
	item.ControllerDelivery = contracts.ControllerDeliveryRoutine
	item.Payload = `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"An update for the role"}}`
	original := rig.keepAttempt(role, item, 3)
	listener := rig.listeners[0]
	rig.claim(listener, holder, contracts.ControllerRoleToken("tt"), liveRoleActEntry)
	rig.claim(listener, holder, role, liveRoleActEntry)
	rig.settle(role)
	parked := rig.stored(bus.KeptRoleOrdinarySubject(role))
	if len(parked) != 1 || parked[0].Sequence <= original.sequence {
		t.Fatalf("role %s's parked lane = %+v, want a copy of original sequence %d", role, parked, original.sequence)
	}
	return original, parked[0]
}

func readParkedExpiryCursor(t *testing.T, rig *hourRig, role string) bus.KeptRoleCursor {
	t.Helper()
	cursor, err := rig.client().ReadKeptRoleCursorAt(rig.ctx, role, bus.KeptRoleOrdinaryCursorSubject(role))
	if err != nil {
		t.Fatalf("read %s's parked cursor: %v", role, err)
	}
	return cursor.Cursor
}

func TestRefusedMarkedExpiryKeepsTheParkedCopy(t *testing.T) {
	t.Parallel()
	const role = "marked-expiry-denied"
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{bus.KeptExpiredSubject(role), markedExpiryTestSubject}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}})
	rig := newHourRigOn(t, server.AdminURL)
	provisionMarkedExpiryTestQueue(t, rig.client().JS())
	denied, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(denied.Close)
	original, parked := parkedExpiryTestCopy(t, rig, role, "41", "ses_marked_expiry_denied")
	var refused error
	cfg := rig.listeners[0].cfg
	cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
		err := denied.PublishKeptCopyExpiry(ctx, notice)
		if notice.DeferredForOrdinaryHolder {
			refused = err
		}
		return err
	}
	rig.moveClock(time.Hour + time.Minute)
	sweepPassEnded(rig.ctx, cfg, newKeptRoleSweep())
	if !forwardRefused(refused) {
		t.Fatalf("expiry of original %d returned %v, want a definitive broker refusal", original.sequence, refused)
	}
	if got := rig.expiryNotices(role); len(got) != 0 {
		t.Fatalf("refused publish left %d notices on the ordinary stream", len(got))
	}
	if info, err := rig.client().JS().StreamInfo(markedExpiryTestStream); err != nil || info.State.Msgs != 0 {
		t.Fatalf("refused publish left messages on the marked stream: %+v (%v)", info, err)
	}
	if cursor := readParkedExpiryCursor(t, rig, role); cursor.Kept >= parked.Sequence {
		t.Fatalf("broker refused expiry of original %d (%v), yet parked cursor advanced to %d across copy %d", original.sequence, refused, cursor.Kept, parked.Sequence)
	}
	if copies := rig.stored(bus.KeptRoleOrdinarySubject(role)); len(copies) != 1 || copies[0].Sequence != parked.Sequence {
		t.Fatalf("after refusal the parked lane holds %+v, want the retryable copy at %d", copies, parked.Sequence)
	}
}

type markedExpiryTestRig struct {
	*hourRig
	database *dispatchstore.Store
	broker   *events.Broker
}

func newMarkedExpiryTestRig(t *testing.T) *markedExpiryTestRig {
	t.Helper()
	rig := &markedExpiryTestRig{hourRig: newHourRig(t), database: migratedDispatchDatabase(t), broker: events.NewBroker()}
	outboxRoleIssue(t, rig.database, "TT-1", "marked-expiry-role")
	provisionMarkedExpiryTestQueue(t, rig.client().JS())
	return rig
}

func (r *markedExpiryTestRig) newCopy(role string) int64 {
	r.t.Helper()
	const key = "TT-1"
	tx, err := r.database.Pool.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	event, err := r.broker.Append(r.ctx, tx, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", IssueKey: new(key), Body: "An update for the role"},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, `update events set published_at = now(), published_destinations = array[$2]::text[] where id = $1`,
		event.ID, contracts.RoleTopicPrefix+role); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	return event.ID
}

func (r *markedExpiryTestRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatalf("prepare expiry fixture: %v", err)
	}
}

func (r *markedExpiryTestRig) park(role string) (int64, laneCopy) {
	r.t.Helper()
	event := r.newCopy(role)
	original, parked := parkedExpiryTestCopy(r.t, r.hourRig, role, fmt.Sprint(event), "ses_marked_expiry_controller")
	r.moveClock(time.Hour + time.Minute)
	r.sweep()
	if cursor := readParkedExpiryCursor(r.t, r.hourRig, role); cursor.Kept != parked.Sequence {
		r.t.Fatalf("successful expiry should transfer parked copy %d, cursor = %+v", parked.Sequence, cursor)
	}
	return event, original
}

func (r *markedExpiryTestRig) ordinaryExpiry(role string) (int64, uint64) {
	r.t.Helper()
	event := r.newCopy(role)
	key := fmt.Sprintf("dispatch-%d", event)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	item.EventID, item.SourceEventID, item.Source, item.DedupeKey = key, fmt.Sprint(event), "dispatch", key
	copy := r.keepAttempt(role, item, 1)
	notice := bus.KeptCopyExpiry{EventID: key, SourceEventID: item.SourceEventID, Role: role, Attempt: 1,
		DedupeKey: key, Sequence: copy.sequence, KeptAt: copy.stored.UnixMilli(), DroppedAt: copy.stored.Add(time.Hour).UnixMilli()}
	if err := r.client().PublishKeptCopyExpiry(r.ctx, notice); err != nil {
		r.t.Fatalf("publish an ordinary expiry: %v", err)
	}
	plain := r.expiryNotices(role)
	if len(plain) != 1 {
		r.t.Fatalf("role %s's ordinary expiry subject holds %d notices, want one", role, len(plain))
	}
	r.exec(`select pg_notify('dispatch_events', '')`)
	return event, plain[0].stored.Sequence
}

func (r *markedExpiryTestRig) waitOrdinary(event int64, sequence uint64) {
	r.t.Helper()
	type result struct {
		Sequence int64
		Kept     bool
	}
	got := testwait.Until(r.t, "the worker to advance the ordinary cursor and keep the ordinary copy again", func() (result, bool) {
		var read result
		if err := r.database.Pool.QueryRow(r.ctx, `select
			coalesce((select sequence from outbox_kept_expiry_cursor), 0),
			exists(select from outbox_role_copy_expiries where event_id = $1 and outcome = 'kept')`, event).
			Scan(&read.Sequence, &read.Kept); err != nil {
			r.t.Fatal(err)
		}
		return read, read.Sequence >= int64(sequence) && read.Kept
	})
	r.t.Logf("ordinary event %d was kept again, expiry cursor %d passed notice %d", event, got.Sequence, sequence)
}

func (r *markedExpiryTestRig) requireQueuedMarked(original laneCopy) uint64 {
	r.t.Helper()
	info, err := r.client().JS().ConsumerInfo(markedExpiryTestStream, markedExpiryTestConsumer)
	if err != nil {
		r.t.Fatal(err)
	}
	if info.NumPending != 1 || info.NumAckPending != 0 {
		r.t.Fatalf("marked consumer has %d pending, %d unacknowledged for original %d, want one unread notice",
			info.NumPending, info.NumAckPending, original.sequence)
	}
	stored, err := r.client().JS().GetLastMsg(markedExpiryTestStream, markedExpiryTestSubject)
	if err != nil {
		r.t.Fatal(err)
	}
	var notice bus.KeptCopyExpiry
	if err := json.Unmarshal(stored.Data, &notice); err != nil || !notice.DeferredForOrdinaryHolder ||
		notice.Sequence != original.sequence || notice.Attempt != 3 || notice.DedupeKey != original.item.DedupeKey {
		r.t.Fatalf("marked notice = %s (%v), want original sequence %d, attempt 3, key %q", stored.Data, err, original.sequence, original.item.DedupeKey)
	}
	r.t.Logf("marked notice %d for original copy %d remains in the broker", stored.Sequence, original.sequence)
	return info.Delivered.Consumer
}

func (r *markedExpiryTestRig) startMarkedOutbox() func() {
	r.t.Helper()
	return runOutboxWithRoleWake(r.t, r.listeners[0].harness, r.database, r.broker, r.client(), nil, true, func(deps *outbox.Deps) {
		deps.ReadMarkedExpiries = r.client().ReadMarkedExpiries
	})
}

func TestOldSchemaKeepsOrdinaryExpiryWorkingWhileMarkedExpiryWaits(t *testing.T) {
	t.Parallel()
	rig := newMarkedExpiryTestRig(t)
	rig.exec(`drop table if exists outbox_marked_role_copy_expiries;
		alter table outbox_role_copy_expiries drop column deferred_for_ordinary_holder`)
	_, original := rig.park("marked-expiry-old-schema")
	event, sequence := rig.ordinaryExpiry("ordinary-on-old-schema")
	rig.startMarkedOutbox()
	rig.waitOrdinary(event, sequence)
	rig.requireQueuedMarked(original)
}
