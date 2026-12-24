package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	engineJournalReportedRequest = "00000000-0000-4000-8000-000000000015"
	engineJournalWantedRequest   = "00000000-0000-4000-8000-000000000016"
)

func TestEngineJournalEmptyCursorPreservesExistingRequestAttempts(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status := engineJournalStatusFact()
	reported := engineJournalRequestFact(2, engineJournalReportedRequest)
	wanted := engineJournalRequestFact(3, engineJournalWantedRequest)
	reader := engineJournalReader(t, engineJournalStep{next: 3, events: []json.RawMessage{status, reported, wanted}})
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST", engineEvents: reader}
	for _, wire := range []json.RawMessage{status, reported, wanted} {
		if err := w.applySequencedEngineEvent(ctx, wire); err != nil {
			t.Fatal(err)
		}
	}
	before := readEngineJournalAttempts(t, ctx, w)
	if len(before) != 2 || before[engineJournalReportedRequest].State != record.SessionWanted || before[engineJournalWantedRequest].State != record.SessionWanted {
		t.Fatalf("original attempt rows = %+v, want two wanted requests", before)
	}
	original := before[engineJournalReportedRequest].AttemptID
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, started, err := record.StartSessionAttempt(ctx, tx, original, 1, "reported-worker")
		if err != nil || !started {
			return fmt.Errorf("start original attempt: changed=%v, error=%v", started, err)
		}
		_, ran, err := record.RunSessionAttempt(ctx, tx, original, 1, "reported-worker", w.clockNow())
		if err != nil || !ran {
			return fmt.Errorf("run original attempt: changed=%v, error=%v", ran, err)
		}
		_, ended, err := record.FinishSessionAttempt(ctx, tx, original, 1, record.SessionEnded, "voluntary", w.clockNow())
		if err != nil || !ended {
			return fmt.Errorf("end original attempt: changed=%v, error=%v", ended, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 0, 1, "in_progress", false)

	if err := deliverEngineJournalHint(ctx, w, wanted); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 3, 1, "in_progress", false)
	after := readEngineJournalAttempts(t, ctx, w)
	if len(after) != 2 || after[engineJournalReportedRequest].AttemptID != original ||
		after[engineJournalReportedRequest].State != record.SessionEnded || !reflect.DeepEqual(after[engineJournalWantedRequest], before[engineJournalWantedRequest]) {
		t.Fatalf("empty cursor changed original request attempts: before %+v, after %+v", before, after)
	}
	requireEngineJournalOnlyWanted(t, ctx, w, before[engineJournalWantedRequest].AttemptID)
}

func TestEngineJournalEmptyCursorDoesNotRecreateReportedWork(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status := engineJournalStatusFact()
	reported := engineJournalRequestFact(2, engineJournalReportedRequest)
	wanted := engineJournalRequestFact(3, engineJournalWantedRequest)
	report := engineJournalReportFact(4, engineJournalReportedRequest, false)
	reader := engineJournalReader(t,
		engineJournalStep{next: 2, events: []json.RawMessage{status, reported}},
		engineJournalStep{after: 2, next: 5, events: []json.RawMessage{wanted, report, engineJournalReportFact(5, engineJournalWantedRequest, true)}},
	)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST", engineEvents: reader}
	if before := readEngineJournalAttempts(t, ctx, w); len(before) != 0 {
		t.Fatalf("fresh local projection had attempt rows: %+v", before)
	}
	if err := deliverEngineJournalHint(ctx, w, engineJournalReportFact(5, engineJournalWantedRequest, true)); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 5, 1, "in_progress", false)
	after := readEngineJournalAttempts(t, ctx, w)
	current := after[engineJournalWantedRequest]
	if current.State != record.SessionWanted {
		t.Fatalf("replay dropped current wanted work: %+v", after)
	}
	requireEngineJournalOnlyWanted(t, ctx, w, current.AttemptID)
}

func TestEngineJournalPreservesAnAttemptWaitingForAWake(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), dispatchProject: "TEST"}
	for _, fact := range []json.RawMessage{engineJournalStatusFact(), engineJournalRequestFact(2, engineJournalReportedRequest)} {
		if err := w.applySequencedEngineEvent(ctx, fact); err != nil {
			t.Fatal(err)
		}
	}
	id := readEngineJournalAttempts(t, ctx, w)[engineJournalReportedRequest].AttemptID
	now := w.clockNow()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, started, err := record.StartSessionAttempt(ctx, tx, id, 1, "waking-worker")
		if err != nil || !started {
			return fmt.Errorf("start attempt: changed=%v, error=%v", started, err)
		}
		_, ran, err := record.RunSessionAttempt(ctx, tx, id, 1, "waking-worker", now)
		if err != nil || !ran {
			return fmt.Errorf("run attempt: changed=%v, error=%v", ran, err)
		}
		wait := record.EngineWait{ID: "engine-journal-wake", AttemptID: id, Issue: "TEST-215", SessionID: "waking-worker",
			RunEpoch: 2, ModeEpoch: 1, WaitingOn: "next instruction", Deadline: now, DeclaredAt: now}
		if _, registered, err := record.RegisterEngineWait(ctx, tx, wait); err != nil || !registered {
			return fmt.Errorf("register wait: registered=%v, error=%v", registered, err)
		}
		if err := record.MarkEngineWaitFact(ctx, tx, record.EngineWaitKey{AttemptID: id, WaitID: wait.ID}, now); err != nil {
			return err
		}
		if settled, err := record.ResolveEngineWait(ctx, tx, id, wait.ID, now); err != nil || !settled {
			return fmt.Errorf("resolve wait: settled=%v, error=%v", settled, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := readEngineJournalAttempts(t, ctx, w)[engineJournalReportedRequest]
	if before.State != record.SessionWanted || before.SessionID != "waking-worker" {
		t.Fatalf("attempt waiting for wake = %+v, want wanted with an accepted session", before)
	}
	if err := w.applySequencedEngineEvent(ctx, engineJournalReportFact(3, engineJournalReportedRequest, false)); err != nil {
		t.Fatal(err)
	}
	if after := readEngineJournalAttempts(t, ctx, w)[engineJournalReportedRequest]; !reflect.DeepEqual(after, before) {
		t.Fatalf("historical report changed attempt waiting for wake: before %+v, after %+v", before, after)
	}
}

func TestEngineJournalBootResumesInterruptedReplayBeforeReadingNotifications(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	status := engineJournalStatusFact()
	requested := engineJournalRequestFact(2, engineJournalReportedRequest)
	cancelled := engineJournalFact(3, "work.session_cancelled", fmt.Sprintf(`{"request_id":%q,"record_revision":2}`, engineJournalReportedRequest))
	wanted := engineJournalRequestFact(4, engineJournalWantedRequest)
	replayed := make(chan struct{})
	requireReplayInProgress := func() {
		select {
		case <-replayed:
			t.Error("released requested starts before reaching the journal tail")
		default:
		}
	}
	reader := engineJournalReader(t,
		engineJournalStep{next: 2, events: []json.RawMessage{status, requested}},
		engineJournalStep{after: 2, status: http.StatusServiceUnavailable, onRead: requireReplayInProgress},
		engineJournalStep{after: 2, next: 4, events: []json.RawMessage{cancelled, wanted}, onRead: requireReplayInProgress},
		engineJournalStep{after: 4, next: 4, events: []json.RawMessage{}, onRead: requireReplayInProgress},
	)
	pool := isolatedOutboxPool(t)
	before := &workflowRuntime{pool: pool, dispatchProject: "TEST", engineEvents: reader}
	if err := deliverEngineJournalHint(ctx, before, requested); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, before, 2, 1, "in_progress", false)
	oldAttempt := readEngineJournalAttempts(t, ctx, before)[engineJournalReportedRequest].AttemptID
	requireEngineJournalOnlyWanted(t, ctx, before, oldAttempt)
	running, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	bus := errors.New("stop before reading broker notifications")
	restarted := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: "TEST", engineEvents: reader,
		dispatch: bootJournalSnapshot{watermark: 2}, engineFeed: engineJournalNoNotifications{err: bus, replayed: replayed}, log: quietLogger()}
	if err := restarted.runEngineFeed(running, replayed); !errors.Is(err, bus) {
		t.Fatalf("read notification feed: %v, want %v", err, bus)
	}
	requireEngineJournalProjection(t, ctx, restarted, 4, 2, "in_progress", false)
	after := readEngineJournalAttempts(t, ctx, restarted)
	if old := after[engineJournalReportedRequest]; old.AttemptID != oldAttempt || old.State != record.SessionEnded {
		t.Fatalf("cancelled original attempt = %+v, want ended attempt %s", old, oldAttempt)
	}
	requireEngineJournalOnlyWanted(t, ctx, restarted, after[engineJournalWantedRequest].AttemptID)
}

type bootJournalSnapshot struct {
	dispatch.Client
	watermark int64
}

func (s bootJournalSnapshot) Snapshot(context.Context, string) (engineevent.EngineSnapshot, error) {
	return engineevent.EngineSnapshot{Project: "TEST", Watermark: s.watermark,
		Issues: []engineevent.EngineSnapshotIssue{{IssueKey: "TEST-215", Status: "in_progress", Revision: 10,
			RunEpoch: 2, Mode: "a2", ModeEpoch: 1, ModeState: "active", CreatedAt: "2026-01-01T00:00:00Z"}},
	}, nil
}

func TestEngineSnapshotSettlesCancelledWorkBeforeAdvancingTheCursor(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	request := engineJournalRequestFact(2, engineJournalReportedRequest)
	cancel := engineJournalFact(3, "work.session_cancelled", fmt.Sprintf(`{"request_id":%q,"record_revision":2}`, engineJournalReportedRequest))
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatchProject: "TEST",
		dispatch: bootJournalSnapshot{watermark: 3}, engineEvents: engineJournalReader(t,
			engineJournalStep{next: 2, events: []json.RawMessage{engineJournalStatusFact(), request}},
			engineJournalStep{after: 2, next: 3, events: []json.RawMessage{cancel}},
		)}
	if err := deliverEngineJournalHint(ctx, w, request); err != nil {
		t.Fatal(err)
	}
	before := readEngineJournalAttempts(t, ctx, w)[engineJournalReportedRequest]
	requireEngineJournalOnlyWanted(t, ctx, w, before.AttemptID)
	if _, err := w.loadEngineSnapshot(ctx, 3); err != nil {
		t.Fatal(err)
	}
	requireEngineJournalProjection(t, ctx, w, 3, 3, "in_progress", false)
	got := readEngineJournalAttempts(t, ctx, w)[engineJournalReportedRequest]
	if got.AttemptID != before.AttemptID || got.State != record.SessionEnded || got.Cause != "cancelled" {
		t.Fatalf("covered cancellation left attempt %+v; want %s ended as cancelled", got, before.AttemptID)
	}
}

func TestEngineWorkersRunOnlyAfterTheStartupReplay(t *testing.T) {
	t.Parallel()
	replayed := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var runs int
	run := func(context.Context) { runs++ }
	runEngineAfterReplay(ctx, replayed, run)
	if runs != 0 {
		t.Fatalf("started %d engine workers while replay was still pending, want zero", runs)
	}
	close(replayed)
	runEngineAfterReplay(t.Context(), replayed, run)
	if runs != 1 {
		t.Fatalf("started %d engine workers after replay, want one", runs)
	}
}

type engineJournalNoNotifications struct {
	jetstream.Consumer
	err      error
	replayed <-chan struct{}
}

func (c engineJournalNoNotifications) Messages(...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	select {
	case <-c.replayed:
	default:
		return nil, errors.New("started reading notifications before the journal replay completed")
	}
	return nil, c.err
}

func engineJournalReportFact(seq int, request string, late bool) json.RawMessage {
	return engineJournalFact(seq, "work.report_recorded", fmt.Sprintf(`{"obligation_id":"00000000-0000-4000-8000-000000000019","request_id":%q,"session_attempt":"00000000-0000-4000-8000-000000000020","outcome":"pass","work_round":1,"late":%t}`, request, late))
}

func engineJournalRequestFact(seq int, request string) json.RawMessage {
	return engineJournalFact(seq, "work.session_requested", fmt.Sprintf(`{"request_id":%q,"role":"implementer","runtime_handle":%q,"agent_key":null,"record_revision":1,"authority_epoch":1}`, request, "rh_"+request))
}

func readEngineJournalAttempts(t *testing.T, ctx context.Context, w *workflowRuntime) map[string]record.EngineAttemptState {
	t.Helper()
	var rows []record.EngineAttemptState
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = record.ReadEngineAttemptState(ctx, tx, "TEST")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	byRequest := make(map[string]record.EngineAttemptState, len(rows))
	for _, row := range rows {
		if _, duplicate := byRequest[row.RequestID]; duplicate {
			t.Fatalf("unexpected duplicate attempt for original request %s: %+v", row.RequestID, rows)
		}
		byRequest[row.RequestID] = row
	}
	return byRequest
}

func requireEngineJournalOnlyWanted(t *testing.T, ctx context.Context, w *workflowRuntime, attempt string) {
	t.Helper()
	var pending []record.EngineRequestedStart
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = record.PendingEngineRequestedStarts(ctx, tx, "TEST")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != attempt {
		t.Fatalf("queued requested starts = %+v, want only current wanted attempt %s", pending, attempt)
	}
}
