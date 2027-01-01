package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func outboxRoleIssue(t *testing.T, database *dispatchstore.Store, key, role string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TT', 1, 'Routed to a role nobody holds', $2, '{"kind":"user","id":"alice"}', 'U')
	`, key, "role:"+role); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
}

func outboxRoleEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, role string) model.Event {
	t.Helper()
	outboxRoleIssue(t, database, key, role)
	return outboxIssueEvent(t, database, broker, key, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
}

func outboxIssueEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, messageID, body string) model.Event {
	t.Helper()
	return outboxEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: messageID, IssueKey: new(key), Body: body}},
	})
}

func outboxEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, event model.Event) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	appended, err := broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return appended
}

func runOutbox(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker) {
	t.Helper()
	runOutboxThrough(t, harness, database, broker, harness.client, nil)
}

func runOutboxThrough(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker, publisher outbox.Publisher, intents model.RelayFunc) {
	t.Helper()
	runOutboxWithRoleWake(t, harness, database, broker, publisher, intents, true)
}

func runOutboxWithRoleWake(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker, publisher outbox.Publisher, intents model.RelayFunc, watch bool, configure ...func(*outbox.Deps)) func() {
	t.Helper()
	holders := roles.NewBuckets(harness.client, roles.Windows{Now: harness.sessionClock.Now})
	deps := outbox.Deps{
		Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
		RoleClaims: holders, Sessions: holders, KeptLanes: harness.client, Intents: intents,
	}
	if watch {
		deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
			return roles.WatchControllerClaims(ctx, harness.client, wake)
		}
	}
	for _, apply := range configure {
		apply(&deps)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		outbox.New(deps).Run(ctx)
		close(stopped)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		testwait.Receive(t, "Dispatch's outbox to stop", stopped)
	})
	t.Cleanup(stop)
	return stop
}

func publishedEventAt(t *testing.T, database *dispatchstore.Store, eventID int64) *time.Time {
	t.Helper()
	var published *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at from events where id = $1`, eventID).Scan(&published); err != nil {
		t.Fatalf("read event %d: %v", eventID, err)
	}
	return published
}

func TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	harness := newListenerDeliveryHarness(t)
	enableRoleFixtureAtomicPublishing(t, harness.client)
	harness.config.controllerDeliveryGate = true
	const (
		role   = "kept-from-the-outbox"
		holder = "ses_kept_from_the_outbox"
		key    = "T-1"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(ctx, nil); err != nil {
		t.Fatalf("initialize the role delivery gate: %v", err)
	}
	var forwards atomic.Int32
	serveKeptControllerDelivery(t, harness.client, gate, func(req bus.ControllerDeliveryReserveRequest) {
		if req.SessionID == holder {
			forwards.Add(1)
		}
	})
	broker := events.NewBroker()
	event := outboxRoleEvent(t, database, broker, key, role)
	runOutbox(t, harness, database, broker)

	testwait.Eventually(t, "Dispatch's outbox to publish the event of an unheld role", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	kept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != subjectnamestest.RoleTopic(role) {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", kept.Topic)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	subject := contracts.LegacyAgentSubject(holder)
	delivered := testwait.Until(t, "the next holder's broker subject to receive the kept Dispatch copy", func() (bus.StoredMessage, bool) {
		stored, err := harness.client.LastStoredMessage(ctx, subject)
		return stored, err == nil
	})
	if delivered.Subject != subject {
		t.Fatalf("the copy reached %s, want the role's next holder subject %s", delivered.Subject, subject)
	}
	state, err := gate.State(ctx, holder)
	if err != nil || state.Epoch == 0 || state.Controller || state.Pending {
		t.Fatalf("read the ordinary holder's confirmed membership: %+v, %v", state, err)
	}
	headers, err := natsgo.DecodeHeadersMsg(delivered.HeaderBlock)
	if err != nil {
		t.Fatalf("decode the stored broker headers: %v", err)
	}
	if got, want := headers.Get(bus.ControllerDeliveryEpochHeader), fmt.Sprint(state.Epoch); got != want {
		t.Fatalf("the forwarded copy carries admission epoch %q, want %q", got, want)
	}
	var forwarded contracts.Envelope
	if err := json.Unmarshal(delivered.Data, &forwarded); err != nil {
		t.Fatalf("decode the forwarded copy: %v", err)
	}
	if forwarded.EventID != kept.EventID {
		t.Fatalf("the next holder received %q, want the original event %q", forwarded.EventID, kept.EventID)
	}
	if want := roleForwardDedupePrefix + kept.DedupeKey; forwarded.DedupeKey != want {
		t.Fatalf("the copy was forwarded under %q, want %q", forwarded.DedupeKey, want)
	}
	if err := drainKeptRole(ctx, *lane.deps.delivery, role, time.Now); err != nil {
		t.Fatalf("walk role %s's kept lane again: %v", role, err)
	}
	copies, err := readStored(ctx, harness.client, subject)
	if err != nil {
		t.Fatalf("read the role holder's stored copies: %v", err)
	}
	if len(copies) != 1 {
		t.Fatalf("the drain forwarded %d copies, want the one Dispatch kept", len(copies))
	}
	if attempts := forwards.Load(); attempts != 1 {
		t.Fatalf("guarded forward attempts = %d, want exactly one", attempts)
	}
}

func TestAKeptRoleSendsOnlyItsAddressedAnswerToAController(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role, holder, issue = "kept-reviewer", "ses_kept_controller", "TT-1"
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	routine := outboxRoleEvent(t, database, broker, issue, role)
	answer := outboxEvent(t, database, broker, model.Event{
		IssueKey: new(issue), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.AskAnsweredEventPayload{NamedTargets: []string{"role:" + role}},
	})
	runOutbox(t, harness, database, broker)
	routineKey := fmt.Sprintf("dispatch-%d", routine.ID)
	answerKey := fmt.Sprintf("dispatch-%d", answer.ID)
	waitForKeptRoleMessage(t, harness.client, role, answerKey)
	ctx := testwait.Context(t)
	first, err := harness.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the first of the two kept copies: %v", err)
	}
	var firstItem contracts.Envelope
	if err := json.Unmarshal(first.Data, &firstItem); err != nil || firstItem.EventID != routineKey {
		t.Fatalf("first kept copy = %q (%v), want the routine copy %q", firstItem.EventID, err, routineKey)
	}
	last, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the tail of the two kept copies: %v", err)
	}
	lane.register(t, holder)
	lane.claim(t, holder, contracts.ControllerRoleToken("tt"))
	lane.claim(t, holder, role)
	testwait.Until(t, "the drain to advance past both kept copies", func() (uint64, bool) {
		cursor, err := harness.client.ReadKeptRoleCursor(ctx, role)
		return cursor.Cursor.Kept, err == nil && cursor.Cursor.Kept >= last.Sequence
	})
	if got, want := lane.keys(), []string{roleForwardDedupePrefix + answerKey}; !slices.Equal(got, want) {
		t.Fatalf("kept copies forwarded to the controller = %v, want only the addressed answer %v", got, want)
	}
}

func TestAKeptRoleRechecksControllerStatusBetweenForwards(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	enableRoleFixtureAtomicPublishing(t, harness.client)
	harness.config.controllerDeliveryGate = true
	const role, holder, issue = "kept-reviewer", "ses_becomes_controller", "TT-1"
	controller := contracts.ControllerRoleToken("tt")
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	ctx := testwait.Context(t)
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(ctx, nil); err != nil {
		t.Fatalf("initialize the role delivery gate: %v", err)
	}
	var reservations atomic.Int32
	serveKeptControllerDelivery(t, harness.client, gate, func(req bus.ControllerDeliveryReserveRequest) {
		if req.SessionID != holder || reservations.Add(1) != 1 {
			return
		}
		if _, _, err := harness.registry.SetRole(holder, "test-machine", controller, false); err != nil {
			t.Errorf("make %s a controller during its first forward: %v", holder, err)
		}
	})
	broker := events.NewBroker()
	first := outboxRoleEvent(t, database, broker, issue, role)
	second := outboxIssueEvent(t, database, broker, issue, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e35", "another routine copy")
	runOutbox(t, harness, database, broker)
	waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", second.ID))
	last, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	lane.register(t, holder)
	lane.claim(t, holder, role)
	testwait.Until(t, "the drain to advance past the role's second copy", func() (uint64, bool) {
		cursor, err := harness.client.ReadKeptRoleCursor(ctx, role)
		return cursor.Cursor.Kept, err == nil && cursor.Cursor.Kept >= last.Sequence
	})
	copies, err := readStored(ctx, harness.client, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatalf("read the holder's stored copies: %v", err)
	}
	got := make([]string, 0, len(copies))
	for _, stored := range copies {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode the copy stored at %d: %v", stored.Sequence, err)
		}
		got = append(got, item.DedupeKey)
	}
	if want := []string{fmt.Sprintf("%sdispatch-%d", roleForwardDedupePrefix, first.ID)}; !slices.Equal(got, want) {
		t.Fatalf("kept copies forwarded before and after the controller claim = %v, want %v", got, want)
	}
	if got := reservations.Load(); got != 1 {
		t.Fatalf("guarded forward reservations for %s = %d, want only the first copy's", holder, got)
	}
}

func TestAKeptRoutineDispatchNoticeWaitsForAnOrdinaryHolder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sourceEventID, answerID  string
		authoredByHolder, seenByHolder bool
	}{
		{name: "outbox event", sourceEventID: "41", answerID: "42"},
		{name: "legacy event", sourceEventID: "legacy-tt-1-message", answerID: "legacy-tt-1-answer"},
		{name: "controller authored it", sourceEventID: "41", answerID: "42", authoredByHolder: true},
		{name: "controller already saw it", sourceEventID: "41", answerID: "42", seenByHolder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			rig.admitRoutineForwards()
			listener := rig.listeners[0]
			const role, dual, ordinary = "kept-reviewer", "ses_kept_dual", "ses_kept_ordinary"
			const secondDual = "ses_kept_second_dual"
			topic := contracts.RoleTopicPrefix + role
			routine := listenerTestEnvelope(topic, "dispatch-"+tc.sourceEventID)
			routine.EventID, routine.Source, routine.SourceEventID = routine.DedupeKey, "dispatch", tc.sourceEventID
			routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
			routine.Payload = `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"A routine update to TT-1"}}`
			if tc.authoredByHolder {
				routine.SourceSession = dual
			}
			if tc.seenByHolder {
				listener.cfg.dedupeCache.Record(bus.MsgIDKey(routine), dual)
			}
			held := rig.keep(role, routine)

			answer := listenerTestEnvelope(topic, "dispatch-"+tc.answerID)
			answer.EventID, answer.Source, answer.SourceEventID = answer.DedupeKey, "dispatch", tc.answerID
			answer.Payload = `{"id":42,"issue_key":"TT-1","project":"TT","type":"ask.answered","payload":{"named_targets":["role:kept-reviewer"]}}`
			answer.ControllerDelivery = contracts.ControllerDeliveryDeliberate
			answer = answer.ForBroker()
			rig.keep(role, answer)
			post := rig.keptForDispatch(listener, role, "btw").item

			entry := liveRoleActEntry
			entry.Capabilities = []string{"btw"}
			rig.claim(listener, dual, contracts.ControllerRoleToken("tt"), entry)
			rig.claim(listener, dual, role, entry)
			rig.settle(role)

			var dualIDs []string
			for _, delivered := range rig.envelopesOn(contracts.LegacyAgentSubject(dual)) {
				dualIDs = append(dualIDs, delivered.EventID)
			}
			slices.Sort(dualIDs)
			want := []string{answer.EventID, post.EventID}
			slices.Sort(want)
			if !slices.Equal(dualIDs, want) {
				t.Errorf("dual-role holder received %v, want the named answer and post %v", dualIDs, want)
			}
			dualCursor := rig.cursor(role)
			deferredSubject := bus.KeptRoleOrdinarySubject(role)
			before := rig.stored(deferredSubject)
			if len(before) != 1 || before[0].Keep.Since.UnixMilli() != held.stored.UnixMilli() {
				t.Fatalf("deferred lane after the first claim = %+v, want one copy retaining store time %s", before, held.stored)
			}
			moves := rig.lines("listener parked a routine role copy for an eligible holder", map[string]any{
				"role": role, "session_id": dual, "event_id": routine.EventID,
				"sequence": float64(held.sequence), "parked_message_id": before[0].MsgID,
			})
			if len(moves) != 1 {
				t.Fatalf("parked copy %d (%s) has %d matching move records, want one", held.sequence, before[0].MsgID, len(moves))
			}
			otherListener := rig.listeners[1]
			rig.claim(otherListener, secondDual, contracts.ControllerRoleToken("zz"), entry)
			rig.claim(otherListener, secondDual, role, entry)
			rig.settle(role)
			if after := rig.stored(deferredSubject); len(after) != 1 || after[0].Sequence != before[0].Sequence {
				t.Fatalf("second dual-role claim changed the deferred lane from %+v to %+v", before, after)
			}
			for _, delivered := range rig.envelopesOn(contracts.LegacyAgentSubject(secondDual)) {
				if delivered.EventID == routine.EventID {
					t.Errorf("second dual-role holder received the withheld routine notice %s", routine.EventID)
				}
			}

			newer := routine
			newer.EventID, newer.SourceEventID, newer.DedupeKey = "dispatch-43", "43", "dispatch-43"
			rig.keep(role, newer)

			rig.claim(otherListener, ordinary, role, liveRoleActEntry)
			rig.settle(role)

			var routineIDs []string
			for _, delivered := range rig.envelopesOn(contracts.LegacyAgentSubject(ordinary)) {
				switch delivered.EventID {
				case routine.EventID:
					routineIDs = append(routineIDs, delivered.EventID)
					if delivered.SourceEventID != routine.SourceEventID || delivered.Payload != routine.Payload || delivered.DedupeKey != roleForwardDedupePrefix+routine.DedupeKey {
						t.Errorf("ordinary holder's copy = %+v, want the original notice %+v under its forward key", delivered, routine)
					}
				case newer.EventID:
					routineIDs = append(routineIDs, delivered.EventID)
				}
			}
			if want := []string{routine.EventID, newer.EventID}; !slices.Equal(routineIDs, want) {
				t.Errorf("ordinary holder received %v, want %v in order (original sequence %d, cursor after dual-role drain %d)", routineIDs, want, held.sequence, dualCursor.Kept)
			}
		})
	}
}

func TestADeferredRoutineNoticeWaitsWhenItsHolderClaimsControllerAtCursorAck(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	rig.admitRoutineForwards()
	first, candidate := rig.listeners[0], rig.listeners[1]
	const role, dual, holder, successor = "kept-reviewer", "ses_kept_dual", "ses_kept_candidate", "ses_kept_successor"
	controller := contracts.ControllerRoleToken("zz")
	routine := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-41")
	routine.EventID, routine.Source, routine.SourceEventID = routine.DedupeKey, "dispatch", "41"
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	routine.Payload = `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"A routine update to TT-1"}}`
	rig.keep(role, routine)
	rig.claim(first, dual, contracts.ControllerRoleToken("tt"), liveRoleActEntry)
	rig.claim(first, dual, role, liveRoleActEntry)
	rig.settle(role)

	deferred := rig.stored(bus.KeptRoleOrdinarySubject(role))
	if len(deferred) != 1 {
		t.Fatalf("dual-role holder left %d deferred copies, want 1", len(deferred))
	}
	sequence := deferred[0].Sequence
	cursorSubject := bus.KeptRoleOrdinaryCursorSubject(role)
	client := candidate.harness.client
	previous := bus.KeptRoleCursor{ForwardUnconfirmed: sequence}
	body, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishCursorAt(rig.ctx, cursorSubject, body, 0); err != nil {
		t.Fatalf("store earlier unconfirmed forward: %v", err)
	}

	var acquire sync.Once
	acquired := make(chan error, 1)
	candidate.cfg.takeoverFaults.set.Store(&takeoverFaultSet{keptCursorAnswered: func(gotRole string) {
		if gotRole != role {
			return
		}
		acquire.Do(func() {
			cursor, err := client.ReadKeptRoleCursorAt(rig.ctx, role, cursorSubject)
			if err == nil && cursor.Cursor.Claiming != sequence {
				err = fmt.Errorf("cursor claimed %d, want deferred sequence %d", cursor.Cursor.Claiming, sequence)
			}
			if err == nil {
				_, _, err = candidate.harness.registry.SetRole(holder, "test-machine", controller, false)
			}
			acquired <- err
		})
	}})
	t.Cleanup(func() { candidate.cfg.takeoverFaults.set.Store(nil) })
	rig.claim(candidate, holder, role, liveRoleActEntry)
	rig.settle(role)
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("acquire controller role at the deferred cursor acknowledgment: %v", err)
		}
	default:
		t.Fatal("the deferred cursor acknowledgment did not acquire the controller role")
	}
	for _, claimedRole := range []string{role, controller} {
		claim, err := candidate.harness.registry.RoleClaimFromLeader(rig.ctx, claimedRole)
		if err != nil || claim.HolderSessionID != holder {
			t.Fatalf("%s claim = %q (%v), want %q", claimedRole, claim.HolderSessionID, err, holder)
		}
	}
	if got := rig.envelopesOn(contracts.LegacyAgentSubject(holder)); len(got) != 0 {
		t.Fatalf("holder that acquired a controller role at the cursor acknowledgment received %d prohibited copies, want 0", len(got))
	}
	if cursor, err := client.ReadKeptRoleCursorAt(rig.ctx, role, cursorSubject); err != nil || cursor.Cursor != previous {
		t.Fatalf("deferred cursor after the ineligible holder = %+v (%v), want released claim %+v", cursor.Cursor, err, previous)
	}

	rig.claim(first, successor, role, liveRoleActEntry)
	rig.settle(role)
	want := bus.KeptRoleCursor{Kept: sequence}
	if cursor, err := client.ReadKeptRoleCursorAt(rig.ctx, role, cursorSubject); err != nil || cursor.Cursor != want {
		t.Fatalf("deferred cursor after successor = %+v (%v), want %+v", cursor.Cursor, err, want)
	}
	copies := rig.envelopesOn(contracts.LegacyAgentSubject(successor))
	if len(copies) != 1 || copies[0].EventID != routine.EventID || copies[0].Payload != routine.Payload {
		t.Fatalf("eligible successor received %+v, want one copy of %s with its original payload", copies, routine.EventID)
	}
}

func TestAnExpiredDeferredRoutineNoticeNamesItsOriginalKeptCopy(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	provisionMarkedExpiryTestQueue(t, rig.client().JS())
	listener := rig.listeners[0]
	const role, holder = "kept-reviewer", "ses_kept_dual"
	routine := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-41")
	routine.EventID, routine.Source, routine.SourceEventID = routine.DedupeKey, "dispatch", "41"
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	routine.Payload = `{"issue_key":"TT-1","project":"TT","type":"message.created","payload":{"body":"A routine update to TT-1"}}`
	keep := func(attempt int) uint64 {
		t.Helper()
		subject := bus.KeptRoleSubject(role)
		msgID := bus.KeptAttemptMsgID(routine.DedupeKey, role, attempt)
		if err := rig.client().PublishStoredAs(rig.ctx, subject, routine, msgID); err != nil {
			t.Fatalf("keep outbox attempt %d: %v", attempt, err)
		}
		stored, err := rig.client().LastStoredMessage(rig.ctx, subject)
		if err != nil || stored.MsgID != msgID {
			t.Fatalf("read outbox attempt %d: stored message id %q (%v), want %q", attempt, stored.MsgID, err, msgID)
		}
		return stored.Sequence
	}

	const parkedAttempt, normalAttempt = 3, 4
	original := keep(parkedAttempt)
	rig.claim(listener, holder, contracts.ControllerRoleToken("tt"), liveRoleActEntry)
	rig.claim(listener, holder, role, liveRoleActEntry)
	rig.settle(role)
	parked := rig.stored(bus.KeptRoleOrdinarySubject(role))
	if len(parked) != 1 || parked[0].Sequence <= original {
		t.Fatalf("ordinary lane holds %+v, want one parked copy after original sequence %d", parked, original)
	}
	normal := keep(normalAttempt)

	rig.moveClock(time.Hour + time.Minute)
	rig.sweep()
	notices := rig.expiryNotices(role)
	if len(notices) != 1 || notices[0].notice.Sequence != normal {
		t.Fatalf("ordinary expiry stream = %+v, want only the original admitted copy at %d", notices, normal)
	}
	marked, err := rig.client().JS().GetLastMsg(markedExpiryTestStream, markedExpiryTestSubject)
	if err != nil {
		t.Fatalf("read the parked expiry from its own stream: %v", err)
	}
	streamID, err := rig.client().StreamID(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var parkedNotice bus.KeptCopyExpiry
	if err := json.Unmarshal(marked.Data, &parkedNotice); err != nil || parkedNotice.SourceStreamID != streamID {
		t.Fatalf("parked expiry %s (%v), want original stream %q", marked.Data, err, streamID)
	}
	notices = append(notices, storedNotice{
		stored: bus.StoredMessage{Data: marked.Data, Sequence: marked.Sequence, Subject: marked.Subject},
		notice: parkedNotice,
	})
	if info, err := rig.client().JS().StreamInfo(markedExpiryTestStream); err != nil || info.State.Msgs != 1 {
		t.Fatalf("marked stream state = %+v (%v), want one parked expiry", info, err)
	}
	for _, want := range []struct {
		sequence uint64
		attempt  int
		deferred bool
	}{
		{original, parkedAttempt, true},
		{normal, normalAttempt, false},
	} {
		index := slices.IndexFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == want.sequence })
		if index < 0 {
			t.Fatalf("no expiry notice names original sequence %d: %+v", want.sequence, notices)
		}
		stored := notices[index]
		if got := stored.notice; got.Attempt != want.attempt || got.DedupeKey != routine.DedupeKey || got.DeferredForOrdinaryHolder != want.deferred {
			t.Fatalf("notice at original sequence %d = %+v, want attempt %d, key %q, deferred %t",
				want.sequence, got, want.attempt, routine.DedupeKey, want.deferred)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(stored.stored.Data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["deferred_for_ordinary_holder"]; present != want.deferred {
			t.Fatalf("marker present at original sequence %d = %t, want %t", want.sequence, present, want.deferred)
		}
	}
}

const custodyFeedRole, custodyFeedPrevious, custodyFeedSuccessor = "legion-tt-controller", "ses_custody_feed_previous", "ses_custody_feed_successor"

func startControllerFeedTakeover(t *testing.T) (*relayRig, *dispatchstore.Store, *events.Broker, *sessionStandIn) {
	t.Helper()
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	rig := newRelayRigPatient(t)
	if _, err := rig.harness.client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	}); err != nil {
		t.Fatalf("provision the controller feed receipt stream: %v", err)
	}
	previous := startSessionStandIn(t, rig.url, custodyFeedPrevious, nil)
	registerThrough(t, subscribeHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedPrevious, "previous-custody-controller")
	grantRoleClaim(t, roleSetHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedPrevious, custodyFeedRole, "previous-custody-controller", false)
	awaitKeptHandoversIdle(t, rig.deps.delivery, custodyFeedRole)
	outboxRoleIssue(t, database, "TT-1", custodyFeedRole)
	return rig, database, broker, previous
}

func addControllerFeedForTakeover(t *testing.T, database *dispatchstore.Store, broker *events.Broker, title string) model.Event {
	t.Helper()
	return outboxEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: title}},
			Text:    "Created TT-1: " + title,
		},
	})
}

func controllerTakeoverFrame(t *testing.T, recipient *sessionStandIn, event model.Event) relayedFrame {
	t.Helper()
	frame := recipient.collect(t, 1, 15*time.Second)[0]
	if item := frame.item; item.EventID != fmt.Sprintf("dispatch-%d", event.ID) ||
		item.SourceEventID != fmt.Sprint(event.ID) || item.Topic != subjectnamestest.RoleTopic(custodyFeedRole) {
		t.Fatalf("relayed frame at %d = %+v, want feed dispatch-%d for %s", frame.seq, item, event.ID, custodyFeedRole)
	}
	return frame
}

func claimControllerFeedSuccessor(t *testing.T, rig *relayRig) *sessionStandIn {
	t.Helper()
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	successor := startSessionStandIn(t, rig.url, custodyFeedSuccessor, nil)
	registerThrough(t, subscribeHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedSuccessor, "successor-custody-controller")
	grantRoleClaim(t, roleSetHandler(rig.deps, "test-machine", logging.New("test")), custodyFeedSuccessor, custodyFeedRole, "successor-custody-controller", false)
	awaitKeptHandoversIdle(t, rig.deps.delivery, custodyFeedRole)
	records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), custodyFeedRole)
	if err != nil || len(records) != 1 || records[0].Record.Previous != custodyFeedPrevious {
		t.Fatalf("takeover records = %+v (%v), want one claim from %s", records, err, custodyFeedPrevious)
	}
	return successor
}

func TestAnUnreadControllerFeedSurvivesNotificationStreamRetention(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, database, broker, previous := startControllerFeedTakeover(t)
	client := rig.harness.client
	event := addControllerFeedForTakeover(t, database, broker, "Unread past broker retention")
	stop := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
	original := controllerTakeoverFrame(t, previous, event)
	previous.reply(original, bus.RelayReplyReceived)
	testwait.Eventually(t, "the first Dispatch worker to record the feed publication", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	stop()

	subject := contracts.LegacyAgentSubject(custodyFeedPrevious)
	info, err := rig.consumers.Info(ctx, custodyFeedPrevious)
	if err != nil || info.Delivered.Stream != original.seq || info.NumAckPending != 1 || info.AckFloor.Stream >= original.seq {
		t.Fatalf("predecessor's consumer before expiry = %+v (%v), want exactly the unread frame at %d pending above its floor", info, err, original.seq)
	}
	stored, err := client.NextStoredMessage(ctx, subject, original.seq)
	if err != nil || stored.Sequence != original.seq || string(stored.Data) != string(original.msg.Data) {
		t.Fatalf("positive control: read original feed %s at %d on %s: got sequence %d, body %s, error %v",
			original.item.EventID, original.seq, subject, stored.Sequence, stored.Data, err)
	}
	assertNothingKept(t, client, custodyFeedRole)
	config, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read notification stream settings: %v", err)
	}
	expiring := config.Config
	expiring.MaxAge = 100 * time.Millisecond
	expiring.Duplicates = min(expiring.Duplicates, expiring.MaxAge)
	testnats.UpdateStream(t, client.JS(), expiring)
	testwait.Eventually(t, fmt.Sprintf("JetStream MaxAge to remove the original feed at %d", original.seq), func() bool {
		if _, err := client.JS().GetMsg(bus.Stream, original.seq, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrMsgNotFound) {
			if err != nil {
				t.Fatalf("read the original sequence during expiration: %v", err)
			}
			return false
		}
		_, err := client.NextStoredMessage(ctx, subject, original.seq)
		return errors.Is(err, natsgo.ErrMsgNotFound)
	})
	testnats.UpdateStream(t, client.JS(), config.Config)
	if publishedEventAt(t, database, event.ID) == nil {
		t.Fatalf("the source event %d lost its recorded publication while the broker expired its frame", event.ID)
	}
	t.Logf("feed %s was pending at sequence %d above floor %d, then JetStream MaxAge %s removed that sequence while Dispatch kept the source event",
		original.item.EventID, original.seq, info.AckFloor.Stream, expiring.MaxAge)

	successor := claimControllerFeedSuccessor(t, rig)
	if _, err := database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = to_timestamp(1) where event_id = $1`, event.ID); err != nil {
		t.Fatalf("make the retained feed due for the successor: %v", err)
	}
	runOutbox(t, rig.harness, database, broker)
	testwait.Eventually(t, "the successor's Dispatch worker to check the original feed's durable debt", func() bool {
		var checked bool
		if err := database.Pool.QueryRow(ctx, `select check_at > now() from outbox_controller_feeds where event_id = $1`, event.ID).Scan(&checked); err != nil {
			t.Fatalf("read the successor's debt check for event %d: %v", event.ID, err)
		}
		return checked
	})
	if count := copiesOf(storedEnvelopes(t, client, contracts.LegacyAgentSubject(custodyFeedSuccessor)), original.item.EventID); count != 1 {
		t.Fatalf("after a custody check, the successor has %d stored copies of expired feed %s, want one", count, original.item.EventID)
	}
	recovered := controllerTakeoverFrame(t, successor, event)
	if recovered.item.Payload != original.item.Payload || recovered.item.PayloadSummary != original.item.PayloadSummary {
		t.Fatalf("recovered feed %s changed payload bytes or summary: %+v", recovered.item.EventID, recovered.item)
	}
	successor.reply(recovered, bus.RelayReplyReceived)
	successor.reply(recovered, bus.ControllerFeedAcceptedReply)
	successor.reply(recovered, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, custodyFeedSuccessor, recovered.seq)
	if n := copiesOf(storedEnvelopes(t, client, contracts.LegacyAgentSubject(custodyFeedSuccessor)), original.item.EventID); n != 1 {
		t.Fatalf("successor has %d stored copies of %s, want one", n, original.item.EventID)
	}
}

type controllerFeedAckCheck struct {
	bus.SessionAcker
	check func()
}

func (a controllerFeedAckCheck) Ack() error {
	a.check()
	return a.SessionAcker.Ack()
}

func TestControllerTakeoverSkipsAnIndividuallyAcknowledgedFeedAboveTheFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, database, broker, previous := startControllerFeedTakeover(t)
	client := rig.harness.client
	stop := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
	first := addControllerFeedForTakeover(t, database, broker, "Earlier unread feed")
	earlier := controllerTakeoverFrame(t, previous, first)
	previous.reply(earlier, bus.RelayReplyReceived)
	second := addControllerFeedForTakeover(t, database, broker, "Later acknowledged feed")
	later := controllerTakeoverFrame(t, previous, second)
	if later.seq <= earlier.seq {
		t.Fatalf("later feed sequence %d did not follow earlier sequence %d", later.seq, earlier.seq)
	}
	requirePending := func(delivered uint64, want int) uint64 {
		t.Helper()
		return testwait.Until(t, fmt.Sprintf("the predecessor's consumer to have delivered through %d with %d acknowledgements pending", delivered, want), func() (uint64, bool) {
			info, err := rig.consumers.Info(ctx, custodyFeedPrevious)
			if err != nil {
				t.Fatalf("read the predecessor's consumer: %v", err)
			}
			return info.AckFloor.Stream, info.Delivered.Stream == delivered && info.NumAckPending == want && info.AckFloor.Stream < earlier.seq
		})
	}
	requirePending(later.seq, 2)
	if got := later.msg.Header.Get(bus.ControllerFeedReceiptHeader); got != "1" {
		t.Fatalf("controller feed at %d advertises receipt version %q, want 1", later.seq, got)
	}
	id, ok := bus.ControllerFeedOf(later.item)
	if !ok {
		t.Fatalf("the relay held no receipt identity for %s", later.item.EventID)
	}
	withHeldRelayFrame(t, rig, later, func(frame *relayFrame) {
		frame.acker = controllerFeedAckCheck{SessionAcker: frame.acker, check: func() {
			_, saved, err := client.ReadControllerFeedReceipt(ctx, id)
			if err != nil || saved.IsZero() {
				t.Errorf("the listener tried to acknowledge sequence %d before its feed receipt was readable: %s (%v)", later.seq, saved, err)
			}
		}}
	})
	previous.reply(later, bus.RelayReplyReceived)
	previous.reply(later, bus.ControllerFeedAcceptedReply)
	previous.reply(later, bus.RelayReplyDone)
	floor := requirePending(later.seq, 1)
	receipt, when, err := client.ReadControllerFeedReceipt(ctx, id)
	if err != nil || when.IsZero() || receipt.Recipient != custodyFeedPrevious || receipt.Sequence != later.seq {
		t.Fatalf("durable receipt of %s = %+v at %s (%v), want %s at %d", later.item.EventID, receipt, when, err, custodyFeedPrevious, later.seq)
	}
	reused := id
	reused.IssuedAt--
	if receipt, when, err := client.ReadControllerFeedReceipt(ctx, reused); err != nil || !when.IsZero() {
		t.Fatalf("a different event reusing the numeric ID sees receipt %+v at %s (%v)", receipt, when, err)
	}
	wrong := earlier.item
	wrong.Payload = strings.Replace(wrong.Payload, "Earlier unread feed", "Different feed content", 1)
	forged, valid := bus.ControllerFeedOf(wrong)
	if !valid || wrong.Payload == earlier.item.Payload {
		t.Fatalf("produce a different feed under the original identity: %+v", wrong)
	}
	if err := client.StoreControllerFeedReceipt(ctx, forged, bus.ControllerFeedReceipt{
		Recipient: custodyFeedPrevious, StreamID: receipt.StreamID, Sequence: earlier.seq,
	}); err != nil {
		t.Fatalf("record the control receipt for the different payload: %v", err)
	}
	original, valid := bus.ControllerFeedOf(earlier.item)
	if _, when, err := client.ReadControllerFeedReceipt(ctx, original); !valid || err != nil || !when.IsZero() {
		t.Fatalf("different bytes under the same event identity settled the original feed: %s (%v)", when, err)
	}
	t.Logf("the listener acknowledged later feed %s at %d individually, leaving earlier feed %s at %d above the unchanged floor %d",
		later.item.EventID, later.seq, earlier.item.EventID, earlier.seq, floor)
	third := addControllerFeedForTakeover(t, database, broker, "Feed ended without acceptance evidence")
	ambiguous := controllerTakeoverFrame(t, previous, third)
	requirePending(ambiguous.seq, 2)
	previous.reply(ambiguous, bus.RelayReplyReceived)
	wrongReply := strings.Replace(ambiguous.msg.Reply, "."+custodyFeedPrevious+".", "."+custodyFeedSuccessor+".", 1)
	if wrongReply == ambiguous.msg.Reply {
		t.Fatalf("the frame's reply does not bind the predecessor: %s", ambiguous.msg.Reply)
	}
	previous.replyOn(wrongReply, bus.ControllerFeedAcceptedReply)
	previous.reply(ambiguous, bus.RelayReplyDone)
	requirePending(ambiguous.seq, 1)
	unproved, ok := bus.ControllerFeedOf(ambiguous.item)
	if !ok {
		t.Fatalf("the relay held no receipt identity for %d", third.ID)
	}
	if receipt, when, err := client.ReadControllerFeedReceipt(ctx, unproved); err != nil || !when.IsZero() {
		t.Fatalf("wrong session plus generic done stored a receipt for %s: %+v at %s (%v)", ambiguous.item.EventID, receipt, when, err)
	}
	testwait.Eventually(t, "the first worker to record all original publications", func() bool {
		return publishedEventAt(t, database, first.ID) != nil && publishedEventAt(t, database, second.ID) != nil && publishedEventAt(t, database, third.ID) != nil
	})
	stop()
	if stored, err := client.NextStoredMessage(ctx, contracts.LegacyAgentSubject(custodyFeedPrevious), later.seq); err != nil || stored.Sequence != later.seq {
		t.Fatalf("the individually acknowledged feed at %d must still be readable to the takeover scan: got %d (%v)", later.seq, stored.Sequence, err)
	}
	claimControllerFeedSuccessor(t, rig)
	runOutbox(t, rig.harness, database, broker)
	subject := contracts.LegacyAgentSubject(custodyFeedSuccessor)
	testwait.Eventually(t, "the earlier unread feed and the feed without acceptance evidence to reach the successor", func() bool {
		copies := storedEnvelopes(t, client, subject)
		return copiesOf(copies, earlier.item.EventID) > 0 && copiesOf(copies, ambiguous.item.EventID) > 0
	})
	copies := storedEnvelopes(t, client, subject)
	if a, b, c := copiesOf(copies, earlier.item.EventID), copiesOf(copies, later.item.EventID), copiesOf(copies, ambiguous.item.EventID); a != 1 || b != 0 || c != 1 {
		t.Fatalf("successor has %d copies of unread %s, %d of accepted %s and %d of %s without acceptance evidence, want one, zero and one",
			a, earlier.item.EventID, b, later.item.EventID, c, ambiguous.item.EventID)
	}
}

const receiptsFullHolder = "ses_receipts_full_controller"

// answerControllerFeedsTaken answers as a holder's session does: it takes each controller feed
// every time the relay sends it, and answers any other frame done.
func answerControllerFeedsTaken(frame relayedFrame) []string {
	if frame.msg.Header.Get(bus.ControllerFeedReceiptHeader) != "" {
		return []string{bus.RelayReplyReceived, bus.ControllerFeedAcceptedReply}
	}
	return answerDone(frame)
}

// provisionFullControllerFeedReceipts provisions the receipt store with a byte limit and
// DiscardNew, fills it, and requires that it refuses a new receipt at its byte limit.
func provisionFullControllerFeedReceipts(t *testing.T, client *bus.Client) {
	t.Helper()
	if _, err := client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1, MaxBytes: 64 << 10, Discard: natsgo.DiscardNew,
	}); err != nil {
		t.Fatalf("provision the controller feed receipt stream with a byte limit: %v", err)
	}
	testnats.FillStream(t, client.JS(), topology.ControllerFeedReceiptsStream, topology.ControllerFeedReceiptPrefix+"fill")
	probe := bus.ControllerFeedID{Role: custodyFeedRole, Project: "TT", EventID: 1, IssuedAt: 1, Digest: strings.Repeat("0", 64)}
	err := client.StoreControllerFeedReceipt(testwait.Context(t), probe, bus.ControllerFeedReceipt{Recipient: "ses_receipt_probe", StreamID: "probe", Sequence: 1})
	var refused *natsgo.APIError
	if !errors.As(err, &refused) || refused.ErrorCode != 10077 || refused.Description != "maximum bytes exceeded" {
		t.Fatalf("a receipt written to the filled store answered %v, want the store's refusal at its byte limit (10077, maximum bytes exceeded)", err)
	}
}

// requireFullReceiptsCounted requires that the listener logged each receipt the full store refused
// once at ERROR and counted it.
func requireFullReceiptsCounted(t *testing.T, harness listenerDeliveryHarness, want int) {
	t.Helper()
	logged := 0
	for line := range strings.Lines(harness.logs.String()) {
		var record struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Msg != controllerFeedReceiptFullLine {
			continue
		}
		if record.Level != "ERROR" {
			t.Fatalf("the listener logged a receipt the full store refused at %s, want ERROR: %s", record.Level, line)
		}
		logged++
	}
	if counted := counterValue(t, metricsBody(t, harness), "test_controller_feed_receipts_full"); logged != want || counted != int64(want) {
		t.Fatalf("the listener logged %d receipts the full store refused and counted %d, want %d of each", logged, counted, want)
	}
}

// A holder takes two controller feeds while the receipt store is full, so the listener stores
// neither receipt. Here the holder's consumer holds one unacknowledged message at a time, so a
// taken feed the listener does not acknowledge holds back the next message. No feed is lost, the
// holder is sent each feed at most once more, and the second feed reaches it while the first
// feed's receipt is still refused. The one copy more is Dispatch's custody's: it finds no receipt
// and sends a feed again once the holder's mailbox no longer holds its copy, never while the
// mailbox holds one.
func TestAFullReceiptStoreSendsTheControllerFeedHolderAtMostOneMoreCopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	rig := newRelayRigPatient(t, func(relays *sessionRelays) {
		relays.nakDelay = 20 * time.Millisecond
		relays.delivery.consumers.SetMaxAckPending(1)
	})
	client := rig.harness.client
	provisionFullControllerFeedReceipts(t, client)
	holder := startSessionStandIn(t, rig.url, receiptsFullHolder, answerControllerFeedsTaken)
	registerThrough(t, subscribeHandler(rig.deps, "test-machine", logging.New("test")), receiptsFullHolder, "receipts-full-controller")
	grantRoleClaim(t, roleSetHandler(rig.deps, "test-machine", logging.New("test")), receiptsFullHolder, custodyFeedRole, "receipts-full-controller", false)
	awaitKeptHandoversIdle(t, rig.deps.delivery, custodyFeedRole)
	outboxRoleIssue(t, database, "TT-1", custodyFeedRole)
	if limit := testwait.Until(t, "the holder's consumer", func() (int, bool) {
		info, err := rig.consumers.Info(ctx, receiptsFullHolder)
		if err != nil {
			return 0, false
		}
		return info.Config.MaxAckPending, true
	}); limit != 1 {
		t.Fatalf("the holder's consumer holds %d unacknowledged messages at a time, want 1", limit)
	}

	first := addControllerFeedForTakeover(t, database, broker, "Taken while the receipt store is full")
	stop := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
	taken := controllerTakeoverFrame(t, holder, first)
	second := addControllerFeedForTakeover(t, database, broker, "Sent after the refused receipt")
	next := holder.collect(t, 1, 15*time.Second)[0]
	if want := fmt.Sprintf("dispatch-%d", second.ID); next.item.EventID != want {
		t.Fatalf("after the holder took feed %s at %d and the full store refused its receipt, the relay sent %s at %d, want the next feed %s: the listener must neither send the taken feed again nor hold the next one behind it",
			taken.item.EventID, taken.seq, next.item.EventID, next.seq, want)
	}
	awaitAcked(t, rig.consumers, receiptsFullHolder, next.seq)
	feeds := []relayedFrame{taken, next}
	for _, feed := range feeds {
		if accepted, err := bus.AcceptedControllerFeed(ctx, client, bus.ControllerFeedReceiptIDs(feed.item)); err != nil || !accepted.IsZero() {
			t.Fatalf("the full store holds a receipt of %s from %s (%v), want none", feed.item.EventID, accepted, err)
		}
	}
	requireFullReceiptsCounted(t, rig.harness, 2)
	testwait.Eventually(t, "Dispatch to record both feeds' publication", func() bool {
		return publishedEventAt(t, database, first.ID) != nil && publishedEventAt(t, database, second.ID) != nil
	})
	stop()

	mailbox := contracts.LegacyAgentSubject(receiptsFullHolder)
	eventIDs := []int64{first.ID, second.ID}
	checkCustody := func(when string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = to_timestamp(1) where event_id = any($1)`, eventIDs); err != nil {
			t.Fatalf("make both feeds due for Dispatch's custody %s: %v", when, err)
		}
		stopCustody := runOutboxWithRoleWake(t, rig.harness, database, broker, client, nil, true)
		testwait.Eventually(t, "Dispatch's custody to check both feeds "+when, func() bool {
			var due int
			if err := database.Pool.QueryRow(ctx, `select count(*) from outbox_controller_feeds where event_id = any($1) and check_at <= now()`, eventIDs).Scan(&due); err != nil {
				t.Fatalf("read the feeds' custody checks %s: %v", when, err)
			}
			return due == 0
		})
		stopCustody()
		held := storedEnvelopes(t, client, mailbox)
		for _, feed := range feeds {
			if n := copiesOf(held, feed.item.EventID); n != 1 {
				t.Fatalf("after Dispatch's custody checked the feeds %s, the holder's mailbox holds %d copies of %s, want one", when, n, feed.item.EventID)
			}
		}
	}
	checkCustody("while the holder's mailbox holds their copies")
	holder.none(t, time.Second)

	config, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read notification stream settings: %v", err)
	}
	expiring := config.Config
	expiring.MaxAge = 100 * time.Millisecond
	expiring.Duplicates = min(expiring.Duplicates, expiring.MaxAge)
	testnats.UpdateStream(t, client.JS(), expiring)
	testwait.Eventually(t, "JetStream MaxAge to remove the holder's copies of both feeds", func() bool {
		for _, feed := range feeds {
			if _, err := client.JS().GetMsg(bus.Stream, feed.seq, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrMsgNotFound) {
				if err != nil {
					t.Fatalf("read the holder's copy at %d during expiration: %v", feed.seq, err)
				}
				return false
			}
		}
		return true
	})
	testnats.UpdateStream(t, client.JS(), config.Config)

	checkCustody("once the holder's mailbox no longer holds their copies")
	sent := map[string]int{}
	var last uint64
	for _, again := range holder.collect(t, 2, 15*time.Second) {
		sent[again.item.EventID]++
		last = max(last, again.seq)
	}
	for _, feed := range feeds {
		if sent[feed.item.EventID] != 1 {
			t.Fatalf("once the holder's copies were gone, Dispatch's custody sent the holder %v, want each feed once more", sent)
		}
	}
	awaitAcked(t, rig.consumers, receiptsFullHolder, last)
	requireFullReceiptsCounted(t, rig.harness, 4)
	checkCustody("while the holder's mailbox holds the copies custody sent")
	holder.none(t, time.Second)
	t.Logf("the holder took feeds %s and %s twice each: from the outbox while the receipt store was full, then once from custody after their copies left the stream", taken.item.EventID, next.item.EventID)
}

// Control: a receipt write that fails for another reason than a full store still gives the frame
// back, so the consumer sends the feed again. With no receipt store at all, the holder is sent the
// taken feed a second time: the count of copies above sees a copy the listener sends again.
func TestAControllerFeedReceiptWriteThatFailsForNowSendsTheFeedAgain(t *testing.T) {
	t.Parallel()
	const holder = "ses_receipts_absent_controller"
	rig := newRelayRigPatient(t, func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })
	standIn := startSessionStandIn(t, rig.url, holder, answerControllerFeedsTaken)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	feed := listenerTestEnvelope(contracts.RoleTopicPrefix+custodyFeedRole, "receipts-absent-feed")
	feed.EventID, feed.SourceEventID, feed.Source, feed.SourceSession = "dispatch-41", "41", "dispatch", ""
	feed.Payload = `{"id":41,"type":"controller.feed","project":"TT","actor":{"kind":"system","id":"controller-feed"},"payload":{"project":"TT"}}`
	if _, ok := bus.ControllerFeedOf(feed); !ok {
		t.Fatalf("the fixture is no controller feed: %+v", feed)
	}
	seq := storeOwed(t, rig, holder, feed, nil)
	for i, frame := range standIn.receive(t, 2) {
		if frame.item.EventID != feed.EventID || frame.seq != seq {
			t.Fatalf("delivery %d to the holder is %s at %d, want feed %s at %d sent again", i+1, frame.item.EventID, frame.seq, feed.EventID, seq)
		}
	}
}

func TestTheControllerWhoClaimsAVacantRoleReceivesItsPendingFeed(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-tt-controller", "ses_kept_feed_controller"
	const text = "Created TT-1: Routed to a role nobody holds"
	harness := newListenerDeliveryHarness(t)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, "TT-1", role)
	event := outboxEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: "Routed to a role nobody holds"}},
			Text:    text,
		},
	})
	runOutboxWithRoleWake(t, harness, database, broker, harness.client, nil, false)
	key := fmt.Sprintf("dispatch-%d", event.ID)
	testwait.Eventually(t, "Dispatch to schedule another try for the vacant role", func() bool {
		var pending bool
		if err := database.Pool.QueryRow(t.Context(), `
			select published_at is null and next_attempt_at is not null from events where id = $1
		`, event.ID).Scan(&pending); err != nil {
			t.Fatalf("read the pending controller feed: %v", err)
		}
		return pending
	})
	assertNothingKept(t, harness.client, role)

	lane.register(t, holder)
	lane.claim(t, holder, role)
	testwait.Eventually(t, "Dispatch's scheduled retry to reach the new holder without a role wake", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatalf("read the controller's copy: %v", err)
	}
	var received contracts.Envelope
	if err := json.Unmarshal(stored.Data, &received); err != nil {
		t.Fatalf("decode the controller's copy: %v", err)
	}
	var body struct {
		Type    string                           `json:"type"`
		Payload model.ControllerFeedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(received.Payload), &body); err != nil {
		t.Fatalf("decode the controller's feed event: %v", err)
	}
	if received.Topic != subjectnamestest.RoleTopic("legion-tt-controller") || received.DedupeKey != roleForwardDedupePrefix+key ||
		received.KeptAt != nil || body.Type != "controller.feed" || body.Payload.Project != "TT" || body.Payload.Text != text {
		t.Fatalf("received %+v with payload %+v, want the pending feed %s and its text", received, body, key)
	}
}

func TestAControllerRoleClaimWakesItsPendingFeedBeforeRetry(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, false)
}

func TestAReplacementControllerClaimWakesAFeedWaitingOnAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, true)
}

func testControllerClaimWakesPendingFeed(t *testing.T, replacing bool) {
	t.Helper()
	const role, holder = "legion-tt-controller", "ses_claim_wakes_feed"
	seed, public := testnats.User(t)
	grant := natsgrant.FamilyDeny(natsgrant.Dispatch("claim-wake-test", storeWords), natsgrant.FamilyGrantListener)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, server.AdminURL))
	dispatch, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect with the Dispatch grant: %v", err)
	}
	t.Cleanup(dispatch.Close)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	if replacing {
		const previous = "ses_claim_wakes_previous"
		lane.register(t, previous)
		lane.claim(t, previous, role)
		harness.sessionClock.Advance(session.LiveWindow + time.Minute)
		read := roles.NewBuckets(dispatch, roles.Windows{Now: harness.sessionClock.Now})
		if resolution, err := roles.ResolveHolder(t.Context(), read, read, role); err != nil || resolution.HolderState != session.Unresponsive {
			t.Fatalf("before appending the feed: holder state %s, error %v; want unresponsive", resolution.HolderState, err)
		}
	}
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, "TT-1", role)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee)
		values ('OTHER', 'Other', 'alice')`); err != nil {
		t.Fatalf("create the other project: %v", err)
	}
	addFeed := func(project string) model.Event {
		t.Helper()
		return outboxEvent(t, database, broker, model.Event{
			ProjectKey: &project, Project: project, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
			Payload: model.ControllerFeedEventPayload{Project: project, Text: "A feed waiting for a holder"},
		})
	}
	event, other := addFeed("TT"), addFeed("OTHER")
	dispatchHarness := harness
	dispatchHarness.client = dispatch
	runOutbox(t, dispatchHarness, database, broker)
	testwait.Eventually(t, "both feeds to wait for their project's controller", func() bool {
		var pending int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from events where id in ($1, $2) and published_at is null and next_attempt_at is not null
		`, event.ID, other.ID).Scan(&pending); err != nil {
			t.Fatalf("read pending feeds: %v", err)
		}
		return pending == 2
	})
	if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour'
		where id in ($1, $2)`, event.ID, other.ID); err != nil {
		t.Fatalf("keep both retries outside the test's observation window: %v", err)
	}
	if replacing {
		harness.sessionClock.Advance(session.GoneHorizon)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	testwait.Eventually(t, "the real role claim to deliver its feed without waiting for the retry", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	var unrelatedStillWaiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select published_at is null and next_attempt_at > now() + interval '30 minutes' from events where id = $1
	`, other.ID).Scan(&unrelatedStillWaiting); err != nil || !unrelatedStillWaiting {
		t.Fatalf("other project's retry moved on this claim: waiting=%v, error=%v", unrelatedStillWaiting, err)
	}
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatalf("read the controller's copy: %v", err)
	}
	var received contracts.Envelope
	if err := json.Unmarshal(stored.Data, &received); err != nil {
		t.Fatalf("decode the controller's copy: %v", err)
	}
	if received.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("controller received feed %q, want %d", received.SourceEventID, event.ID)
	}
}

// The role copy of a person's comment is routine (classifyOutboxRoleCopy in the outbox), and it
// stays routine where it reaches a session under that session's own mention key: the class is
// fixed when the outbox keeps the copy, before any holder is known, and both forwarders of it,
// the drain and the outbox's handover behind the keep, store it through admission
// (bus.PublishAutomaticEnvelope) under one MsgId. So the listener runs with the controller
// delivery gate on, a reservation server stands in for the Dispatch worker, and the forward is
// read from the copy the stream stored on the holder's subject.
func TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	enableRoleFixtureAtomicPublishing(t, harness.client)
	harness.config.controllerDeliveryGate = true
	const (
		role   = "kept-for-the-mentioned-session"
		holder = "ses_mentioned_by_the_held_comment"
		key    = "T-1"
	)
	roleTopic := subjectnamestest.RoleTopic(role)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	gate, reservations := keptRoleAdmission(t, harness.client, database, holder)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, key, role)
	event, mentionKeys := outboxFailedRoleComment(t, database, broker, key, role, holder)
	mentionKey := mentionKeys[0]
	runOutbox(t, harness, database, broker)

	kept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != roleTopic || kept.MentionDedupeKeys[holder] != mentionKey {
		t.Fatalf("the kept copy is on topic %q with the mention keys %v, want the role topic with %s's own key %q",
			kept.Topic, kept.MentionDedupeKeys, holder, mentionKey)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	subject := contracts.LegacyAgentSubject(holder)
	handed := awaitStoredForward(t, harness.client, subject, "the mentioned session's broker subject to store the kept copy the drain hands over")

	if handed.stored.Subject != subject {
		t.Fatalf("the copy reached %s, want the mentioned session's subject %s, which claimed the role", handed.stored.Subject, subject)
	}
	if handed.item.DedupeKey != mentionKey {
		t.Fatalf("the copy was forwarded under %q, want the mention's own key %q, which that session's host drops",
			handed.item.DedupeKey, mentionKey)
	}
	if strings.HasPrefix(handed.item.DedupeKey, roleForwardDedupePrefix) {
		t.Fatalf("the copy forwarded to the session its own mention names carries %q, want no role forward's prefix",
			handed.item.DedupeKey)
	}
	if want := bus.ForwardMsgID(mentionKey, subject); handed.msgID != want {
		t.Fatalf("the forward was stored under %q, want %q: the outbox's own handover of a kept copy names it that, and the stream stores the two as one",
			handed.msgID, want)
	}
	requireOneAdmittedForward(t, harness, lane.deps.delivery, gate, role, holder, handed, reservations)
}

func keptRoleAdmission(t *testing.T, client *bus.Client, database *dispatchstore.Store, holder string) (*dispatchstore.ControllerDeliveryGate, *atomic.Int32) {
	t.Helper()
	gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(testwait.Context(t), nil); err != nil {
		t.Fatalf("initialize the role delivery gate: %v", err)
	}
	var reservations atomic.Int32
	serveKeptControllerDelivery(t, client, gate, func(req bus.ControllerDeliveryReserveRequest) {
		if req.SessionID == holder {
			reservations.Add(1)
		}
	})
	return gate, &reservations
}

func (r *hourRig) admitRoutineForwards() {
	r.t.Helper()
	enableRoleFixtureAtomicPublishing(r.t, r.client())
	gate := dispatchstore.NewControllerDeliveryGate(migratedDispatchDatabase(r.t).Pool)
	if err := gate.Initialize(r.ctx, nil); err != nil {
		r.t.Fatalf("initialize the role delivery gate: %v", err)
	}
	serveKeptControllerDelivery(r.t, r.client(), gate)
	for _, l := range r.listeners {
		l.cfg.controllerDeliveryGate = true
		l.rewire(r.t)
	}
}

type storedForward struct {
	stored bus.StoredMessage
	item   contracts.Envelope
	msgID  string
	epoch  string
}

func decodeStoredForward(t *testing.T, stored bus.StoredMessage) storedForward {
	t.Helper()
	var headers natsgo.Header
	if len(stored.HeaderBlock) != 0 {
		var err error
		if headers, err = natsgo.DecodeHeadersMsg(stored.HeaderBlock); err != nil {
			t.Fatalf("decode the broker headers stored at %d on %s: %v", stored.Sequence, stored.Subject, err)
		}
	}
	forward := storedForward{stored: stored, msgID: headers.Get(natsgo.MsgIdHdr), epoch: headers.Get(bus.ControllerDeliveryEpochHeader)}
	if err := json.Unmarshal(stored.Data, &forward.item); err != nil {
		t.Fatalf("decode the copy stored at %d on %s: %v", stored.Sequence, stored.Subject, err)
	}
	return forward
}

func awaitStoredForward(t *testing.T, client *bus.Client, subject, what string) storedForward {
	t.Helper()
	ctx := testwait.Context(t)
	return decodeStoredForward(t, testwait.Until(t, what, func() (bus.StoredMessage, bool) {
		stored, err := client.LastStoredMessage(ctx, subject)
		return stored, err == nil
	}))
}

func storedRoleForwards(t *testing.T, client *bus.Client, subject string) []storedForward {
	t.Helper()
	copies, err := readStored(testwait.Context(t), client, subject)
	if err != nil {
		t.Fatalf("read the copies stored on %s: %v", subject, err)
	}
	forwards := make([]storedForward, 0, len(copies))
	for _, stored := range copies {
		forwards = append(forwards, decodeStoredForward(t, stored))
	}
	return forwards
}

func requireOneAdmittedForward(t *testing.T, harness listenerDeliveryHarness, cfg *listenerDeliveryHandlerConfig, gate *dispatchstore.ControllerDeliveryGate, role, holder string, handed storedForward, reservations *atomic.Int32) {
	t.Helper()
	state, err := gate.State(testwait.Context(t), holder)
	if err != nil || state.Epoch == 0 || state.Controller || state.Pending {
		t.Fatalf("read the ordinary holder %s's confirmed membership: %+v, %v", holder, state, err)
	}
	if want := fmt.Sprint(state.Epoch); handed.epoch != want {
		t.Fatalf("the forward carries admission epoch %q, want %q: a routine copy reaches an ordinary holder through admission", handed.epoch, want)
	}
	awaitKeptHandoversIdle(t, cfg, role)
	if copies := storedRoleForwards(t, harness.client, handed.stored.Subject); len(copies) != 1 {
		t.Fatalf("%s holds %d copies once the drain is idle, want the one forward of the kept copy", handed.stored.Subject, len(copies))
	}
	if attempts := reservations.Load(); attempts != 1 {
		t.Fatalf("guarded forward attempts to %s = %d, want exactly one", holder, attempts)
	}
}

type keptUnderAClaim struct {
	*bus.Client
	nth   int32
	keeps atomic.Int32
	claim func()

	mu        sync.Mutex
	automatic []string
}

// PublishAutomaticEnvelope and PublishAutomaticEnvelopeUntil record the dedupe key of each copy
// the outbox stored through admission: its own handover of a routine role copy
// (publishAutomaticCopy), which the listener's drain's forwards on the same subject are not.
func (p *keptUnderAClaim) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep) (bus.StoredAck, error) {
	ack, err := p.Client.PublishAutomaticEnvelope(ctx, session, subject, item, messageID, keep)
	p.recordAutomatic(item, err)
	return ack, err
}

func (p *keptUnderAClaim) PublishAutomaticEnvelopeUntil(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep bus.Keep, deadline func() time.Time) (bus.StoredAck, error) {
	ack, err := p.Client.PublishAutomaticEnvelopeUntil(ctx, session, subject, item, messageID, keep, deadline)
	p.recordAutomatic(item, err)
	return ack, err
}

func (p *keptUnderAClaim) recordAutomatic(item contracts.Envelope, err error) {
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.automatic = append(p.automatic, item.DedupeKey)
}

func (p *keptUnderAClaim) automaticKeys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.automatic)
}

func (p *keptUnderAClaim) WindowUntil(deadline func() time.Time) bus.Sender {
	return keptUnderAClaimWindow{Sender: p.Client.WindowUntil(deadline), publisher: p}
}

type keptUnderAClaimWindow struct {
	bus.Sender
	publisher *keptUnderAClaim
}

func (w keptUnderAClaimWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *bus.KeptCopyIdentity) <-chan error {
	if w.publisher.keeps.Add(1) == w.publisher.nth {
		w.publisher.claim()
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func takenForwards(t *testing.T, harness listenerDeliveryHarness, sessionID string) <-chan contracts.Envelope {
	t.Helper()
	taken := make(chan contracts.Envelope, 16)
	sub, err := harness.client.Conn.Subscribe(contracts.LegacyAgentSubject(sessionID), func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			return
		}
		taken <- item
	})
	if err != nil {
		t.Fatalf("subscribe to %s's agent subject: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return taken
}

func keptRoleCopies(t *testing.T, client *bus.Client, role string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []contracts.Envelope
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane after %d: %v", role, seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode role %s's kept copy at %d: %v", role, stored.Sequence, err)
		}
		copies = append(copies, item)
		seq = stored.Sequence + 1
	}
}

// Both copies are routine role copies of a person's message (classifyOutboxRoleCopy), so the
// drain's forward and the outbox's own handover each store theirs through admission: the gate is
// on for the listener and for the outbox, and a reservation server stands in for the Dispatch
// worker. What each forwarder stored is read from the holder's subject and the outbox's record of
// its own admitted handovers.
func TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	enableRoleFixtureAtomicPublishing(t, harness.client)
	harness.config.controllerDeliveryGate = true
	const (
		role   = "kept-past-the-drains-cursor"
		holder = "ses_past_the_drains_cursor"
		key    = "T-1"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	taken := takenForwards(t, harness, holder)
	database := migratedDispatchDatabase(t)
	_, reservations := keptRoleAdmission(t, harness.client, database, holder)
	broker := events.NewBroker()
	ctx := context.Background()
	subject := contracts.LegacyAgentSubject(holder)

	publisher := &keptUnderAClaim{Client: harness.client, nth: 2, claim: func() {
		lane.register(t, holder)
		if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Errorf("claim %s for %s under the keep: %v", role, holder, err)
		}
	}}

	first := outboxRoleEvent(t, database, broker, key, role)
	runOutboxWithRoleWake(t, harness, database, broker, publisher, nil, true, func(deps *outbox.Deps) { deps.ControllerDeliveryGate = true })
	testwait.Eventually(t, "Dispatch's outbox to publish the first event of an unheld role", func() bool {
		return publishedEventAt(t, database, first.ID) != nil
	})
	firstKept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", first.ID))
	lane.register(t, holder)
	lane.claim(t, holder, role)
	if forward := awaitStoredForward(t, harness.client, subject, "the drain's forward of "+firstKept.EventID+" to reach the holder's broker subject"); forward.item.EventID != firstKept.EventID {
		t.Fatalf("the holder's subject first stored event %q, want the drain's forward of the kept %q", forward.item.EventID, firstKept.EventID)
	}
	awaitKeptHandoversIdle(t, lane.deps.delivery, role)
	var drained bus.StoredKeptRoleCursor
	testwait.Eventually(t, "the listener's drain to write role "+role+"'s cursor", func() bool {
		var err error
		drained, err = harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatalf("read role %s's drain cursor: %v", role, err)
		}
		return drained.Cursor.Kept > 0 && drained.Cursor.Claiming == 0
	})

	if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
	second := outboxIssueEvent(t, database, broker, key, "9f2c6e18-40b7-4d35-8a91-5e07c3b8df42", "the issue's next event")

	testwait.Eventually(t, "Dispatch's outbox to publish the issue's next event", func() bool {
		return publishedEventAt(t, database, second.ID) != nil
	})
	secondKey := fmt.Sprintf("dispatch-%d", second.ID)
	var handed contracts.Envelope
	for handed.EventID != secondKey {
		handed = testwait.Receive(t, "a forward of "+secondKey+" to reach the holder on its agent subject", taken)
	}
	if handed.EventID != secondKey || handed.DedupeKey != roleForwardDedupePrefix+secondKey {
		t.Fatalf("the holder was handed event %q under dedupe key %q, want the role forward of the kept %q",
			handed.EventID, handed.DedupeKey, secondKey)
	}
	if handed.KeptAt == nil {
		t.Fatal("the copy reached the holder with no kept_at, want the time the outbox kept it")
	}
	after, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor after the handover: %v", role, err)
	}
	if after != drained {
		t.Fatalf("role %s's drain cursor is %+v after the handover, want the %+v the drain left: the cursor is the listener's to write",
			role, after, drained)
	}
	waitForKeptRoleMessage(t, harness.client, role, secondKey)
	onTheLane := keptRoleCopies(t, harness.client, role)
	if len(onTheLane) != 2 ||
		onTheLane[0].EventID != firstKept.EventID || onTheLane[0].DedupeKey != firstKept.DedupeKey || onTheLane[0].KeptAt != nil ||
		onTheLane[1].EventID != secondKey || onTheLane[1].DedupeKey != secondKey || onTheLane[1].KeptAt != nil {
		t.Fatalf("role %s's kept lane holds %+v, want the copy the drain walked (%s) and then the copy the outbox kept for %s, each as its sender sent it with no kept_at of its own",
			role, onTheLane, firstKept.EventID, secondKey)
	}
	outboxKeys := publisher.automaticKeys()
	var drainKeys []string
	for _, forward := range storedRoleForwards(t, harness.client, subject) {
		if !slices.Contains(outboxKeys, forward.item.DedupeKey) {
			drainKeys = append(drainKeys, forward.item.DedupeKey)
		}
	}
	if len(drainKeys) != 1 || drainKeys[0] != roleForwardDedupePrefix+firstKept.DedupeKey ||
		!slices.Equal(outboxKeys, []string{roleForwardDedupePrefix + secondKey}) || reservations.Load() != 2 {
		t.Fatalf("the listener's drain forwarded %v and the outbox's handover %v, in %d guarded forward attempts, want the drain's forward of the first copy alone: the second reached the holder from the outbox's own handover",
			drainKeys, outboxKeys, reservations.Load())
	}
}
