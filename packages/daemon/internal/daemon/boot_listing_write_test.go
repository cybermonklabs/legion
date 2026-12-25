package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const writeRoot, writeChild, writeTodo = "CAPTURE-870", "CAPTURE-871", "CAPTURE-880"

type writeIdentity int

const (
	noIdentity writeIdentity = iota
	openIdentity
	matchedIdentity
	openLaterIdentity
)

func writeEvent(seq int64, by, status, writeID string) json.RawMessage {
	return childEvent(seq, by, status, writeID, "status")
}

func editEvent(seq int64, by, status string) json.RawMessage {
	return childEvent(seq, by, status, "", "title")
}

func childEvent(seq int64, by, status, writeID, changed string) json.RawMessage {
	actor := map[string]string{"kind": "user", "id": "a-person"}
	switch by {
	case "daemon":
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(writeChild)}
	case "session":
		actor = map[string]string{"kind": "session", "id": "ses_worker"}
	case "b-person":
		actor = map[string]string{"kind": "user", "id": "b-person"}
	}
	payload := map[string]any{"key": writeChild, "status": status, "title": writeChild, "external_links": []any{}}
	if changed != "" {
		payload["changed"] = []string{changed}
	}
	if writeID != "" {
		payload["write_id"] = writeID
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeChild, "seq": seq, "type": "issue.updated", "actor": actor, "notify": true,
		"payload": payload})
	if err != nil {
		panic(err)
	}
	return raw
}

func commentEvent(seq int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":"message.created","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"body":"a note"}}`,
		seq, writeChild, seq))
}

func writeBoard(t *testing.T, identity writeIdentity, writeID, status string, seq int64, log []json.RawMessage, readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	return writeBoardOn(t, record.NewStore(), identity, writeID, status, seq, log, readErr)
}

func writeBoardOn(t *testing.T, records record.Store, identity writeIdentity, writeID, status string, seq int64, log []json.RawMessage,
	readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	w, client, logs, _ := writeBoardOnBus(t, records, identity, writeID, status, seq, log, readErr)
	return w, client, logs
}

func writeBoardOnBus(t *testing.T, records record.Store, identity writeIdentity, writeID, status string, seq int64, log []json.RawMessage,
	readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer, jetstream.JetStream) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers, js := bootClaimConsumersOn(t, pool)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	putOutboxIssue(t, pool, records, record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	parent := writeRoot
	child := record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Planning,
		Generation: 2, NextChange: 2, NextChanges: 1, Status: "in_progress", DispatchStatus: "testing", Rank: "B", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if identity == matchedIdentity {
		child.DispatchStatus, child.LastDispatchSeq = "todo", 2
	}
	putOutboxIssue(t, pool, records, child)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: writeRoot, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, "CAPTURE", writeRoot); err != nil {
			return err
		}
		if identity == noIdentity {
			return nil
		}
		var matched *int64
		if identity == matchedIdentity {
			matched = new(int64(2))
		}
		read := int64(1)
		if identity == openLaterIdentity {
			read = 3
		}
		_, err := tx.Exec(ctx, `insert into status_write_ids (write_id, issue, outbox_row, read_seq, matched_seq) values ($1, $2, 900001, $3, $4)`,
			writeID, writeChild, read, matched)
		return err
	})
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{writeChild: log}, logErrs: map[string]error{writeChild: readErr}}
	under := writeRoot
	client.listed = []dispatch.IssueSummary{
		{Key: writeRoot, ResolvedRepo: "acme/widgets", Title: writeRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: writeChild, ResolvedRepo: "acme/widgets", Title: writeChild, Status: status, Rank: "B", Parent: &under, LastSeq: seq},
		{Key: writeTodo, ResolvedRepo: "acme/widgets", Title: writeTodo, Status: "todo", Rank: "C", HandedOver: true, LastSeq: 1},
	}
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", logger)
	return &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "write-boot",
		log: logger, consumers: consumers,
	}, client, logs, js
}

func applyGivenUpBootSnapshots(t *testing.T, w *workflowRuntime, revisions map[string]int64) {
	t.Helper()
	position, err := store.ReadOnly(t.Context(), w.pool, "read the fixture's given-up boot snapshots",
		func(ctx context.Context, tx pgx.Tx) (intake.DispatchConsumerPosition, error) {
			target, candidates, err := w.admission.HoldCandidates(ctx, tx)
			if err != nil {
				return intake.DispatchConsumerPosition{}, err
			}
			proof := intake.DispatchHoldProof{Target: target, Keys: make(map[string]intake.DispatchHold, len(revisions))}
			for key, revision := range revisions {
				hold, held := candidates[key]
				if !held || hold.ListedSeq != revision || hold.AppliedSeq >= revision {
					return intake.DispatchConsumerPosition{}, fmt.Errorf("held snapshot of %s at revision %d: candidate is %+v (held %t)", key, revision, hold, held)
				}
				hold.CheckedSeq, hold.SnapshotSeq = revision, revision
				proof.Keys[key] = hold
			}
			return intake.DispatchConsumerPosition{AckFloorStream: target, HoldProof: &proof}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(t.Context(), w.pool, "dispatch", "boot-snapshot:"+uuid.NewString(), position, w.handlers...); err != nil {
		t.Fatalf("apply the given-up boot snapshots %v: %v", revisions, err)
	}
	for key, revision := range revisions {
		if w.admission.HoldsIssue(key) {
			t.Errorf("%s stayed held after applying its confirmed boot snapshot at revision %d", key, revision)
		}
	}
}

func historyAtConfirmedListing(t *testing.T, identity writeIdentity, writeID, status string, revision int64,
	history []json.RawMessage, initial *record.Issue, want *intake.StatusChange) []json.RawMessage {
	t.Helper()
	t.Run("later mutation pending", func(t *testing.T) {
		ctx := t.Context()
		var first struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(history[0], &first); err != nil || first.Seq != revision {
			t.Fatalf("first event of %s has revision %d (%v), want the listing's revision %d", writeChild, first.Seq, err, revision)
		}
		later, err := intake.StatusChangeOf(history[1])
		if err != nil || !later.Changed || later.Seq <= revision {
			t.Fatalf("next event of %s = %+v (%v), want a status change after revision %d", writeChild, later, err, revision)
		}
		pending, client, _, js := writeBoardOnBus(t, record.NewStore(), identity, writeID, status, revision, history, nil)
		if initial != nil {
			putOutboxIssue(t, pending.pool, pending.records, *initial)
		}
		recorded := readIssue(t, pending.pool, writeChild)
		if recorded == nil {
			t.Fatalf("%s has no record before reading the listing's history", writeChild)
		}
		got, err := pending.listedWrite(ctx, *recorded, intake.ListedIssue(client.listed[1]), false)
		if err != nil || want == nil && got != nil || want != nil && (got == nil || *got != *want) {
			t.Fatalf("write selected at revision %d with a later status change present = %+v (%v), want the listed revision's attribution %+v",
				revision, got, err, want)
		}
		assertBootHoldsPendingWrites(t, pending, js, *recorded, revision, writeID, history[1:])
	})
	return history[:1]
}

func assertBootHoldsPendingWrites(t *testing.T, w *workflowRuntime, js jetstream.JetStream, before record.Issue, revision int64, writeID string, later []json.RawMessage) {
	t.Helper()
	ctx := t.Context()
	slots := slotHolders(t, w.pool)
	matched := writeMatchedAt(t, w.pool, writeID)
	outboxCount := func() int {
		t.Helper()
		var rows int
		if err := w.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1`, before.Key).Scan(&rows); err != nil {
			t.Fatalf("count outbox rows for %s: %v", before.Key, err)
		}
		return rows
	}
	writes := outboxCount()
	for _, event := range later {
		var header struct {
			ID       int64  `json:"id"`
			IssueKey string `json:"issue_key"`
			Type     string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil || header.ID <= 0 || header.IssueKey != before.Key || header.Type != "issue.updated" {
			t.Fatalf("the later Dispatch mutation of %s = %+v (%v)", before.Key, header, err)
		}
		subject := "notifications.dispatch.issue." + w.dispatchProject + "." + header.IssueKey + "." + header.Type
		publishEnvelopeOn(t, js, subject, "dispatch", intake.DispatchEventID(header.ID), string(event))
	}
	if err := w.reconcile(ctx); err != nil {
		t.Fatalf("boot with the later mutation pending: %v", err)
	}
	target := w.admission.Target()
	position, err := w.consumers.DispatchPosition(ctx)
	if err != nil || target <= 0 || position.Idle || position.AckFloorStream >= target {
		t.Fatalf("position with the later mutation pending = %+v (%v), want busy below boot target %d", position, err, target)
	}
	hold, err := store.ReadOnly(ctx, w.pool, "read the boot hold while the later mutation is pending",
		func(ctx context.Context, tx pgx.Tx) (intake.DispatchHold, error) {
			_, candidates, err := w.admission.HoldCandidates(ctx, tx)
			return candidates[before.Key], err
		})
	if err != nil || !w.admission.HoldsIssue(before.Key) || hold.ListedSeq != revision {
		t.Fatalf("%s held at %+v (%v), want a hold at listed revision %d", before.Key, hold, err, revision)
	}
	pending := errors.New("Dispatch proof reads must not start while the later mutation is pending")
	proof, err := w.consumers.CheckDispatchHolds(ctx, position.AckFloorStream, target, map[string]intake.DispatchHold{before.Key: hold},
		func(context.Context, string, int64) (dispatch.EventPage, error) { return dispatch.EventPage{}, pending },
		func(context.Context, string) (dispatch.Issue, error) { return dispatch.Issue{}, pending },
		func(context.Context, string, int64) (bool, error) { return false, pending })
	if err != nil || len(proof.Keys) != 0 || !w.admission.HoldsIssue(before.Key) {
		t.Fatalf("release proof for %s while its later mutation is pending = %+v (%v), want an empty proof and the hold preserved", before.Key, proof, err)
	}
	after := readIssue(t, w.pool, before.Key)
	if after == nil || after.Phase != before.Phase || after.Status != before.Status || after.DispatchStatus != before.DispatchStatus ||
		after.LastDispatchSeq != before.LastDispatchSeq || after.Generation != before.Generation || after.NextChange != before.NextChange {
		t.Fatalf("%s changed while held: before %+v, after %+v", before.Key, before, after)
	}
	if got := outboxCount(); got != writes {
		t.Fatalf("outbox rows for held issue %s = %d, want the original %d", before.Key, got, writes)
	}
	if got := writeMatchedAt(t, w.pool, writeID); got != matched {
		t.Fatalf("write %s matched at %d while %s is held, want the original %d", writeID, got, before.Key, matched)
	}
	if before.Phase == phase.Planning {
		parent := readIssue(t, w.pool, writeRoot)
		if parent == nil || parent.Phase != phase.AwaitingChildren || parent.ChildrenWait == nil ||
			!slices.Contains(parent.ChildrenWait.Children, before.Key) {
			t.Fatalf("parent after boot = %+v, want it waiting on %s before that child releases", parent, before.Key)
		}
		slots = slices.DeleteFunc(slots, func(key string) bool { return key == writeRoot })
	}
	if got := slotHolders(t, w.pool); !slices.Equal(got, slots) {
		t.Fatalf("slots while %s is held = %v, want %v after any parent slot is returned", before.Key, got, slots)
	}
}

func closedWriteChild() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: "retro", Rank: "B", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func parkedWriteChild() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, NextChange: 2, NextChanges: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B", LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func writeMatchedAt(t *testing.T, pool *store.Pool, writeID string) int64 {
	t.Helper()
	var matched int64
	err := pool.QueryRow(context.Background(), `select coalesce(matched_seq, 0) from status_write_ids where write_id = $1`, writeID).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return -1
	}
	if err != nil {
		t.Fatalf("read the identity %s: %v", writeID, err)
	}
	return matched
}

func writeReasserts(t *testing.T, pool *store.Pool) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		writeChild, string(record.OutboxKindDispatchStatus), string(record.ReassertStatusRow))
	if err != nil {
		t.Fatalf("read the re-assert rows of %s: %v", writeChild, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the re-assert rows of %s: %v", writeChild, err)
	}
	writes := make([]record.StatusWrite, 0, len(payloads))
	for _, payload := range payloads {
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode a re-assert row of %s from %s: %v", writeChild, payload, err)
		}
		writes = append(writes, write)
	}
	return writes
}

func TestTheBootListingNamesTheWriteOfItsNewestStatusChange(t *testing.T) {
	t.Parallel()
	write := uuid.NewString()
	markedListing := &intake.StatusChange{
		Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "session", ID: "legion-daemon:CAPTURE"},
		DaemonActor: true, WriteID: write,
	}
	kept := func(seq int64) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			if got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Planning || got.Status != "in_progress" || got.DispatchStatus != "todo" ||
				got.LastDispatchSeq != seq {
				t.Fatalf("%s after the listing = generation %d, change %d, %s with %s, Dispatch's %s at %d; want its change 2 in planning with in_progress, Dispatch's todo at %d",
					writeChild, got.Generation, got.NextChange, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, seq)
			}
		}
	}
	guarded := func(seq int64) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			kept(seq)(t, got)
			if got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 {
				t.Fatalf("%s after the listing is readmitted at generation %d, sequence %d; want no re-admission: the guard keeps its change 2",
					writeChild, got.ReadmittedGeneration, got.ReadmittedSeq)
			}
		}
	}
	keptParked := func(seq int64) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			if got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Done || got.Status != "backlog" || got.DispatchStatus != "todo" ||
				got.LastDispatchSeq != seq {
				t.Fatalf("%s after the listing = generation %d, change %d, %s with %s, Dispatch's %s at %d; want its change 2 at done with backlog, Dispatch's todo at %d",
					writeChild, got.Generation, got.NextChange, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, seq)
			}
		}
	}
	reentered := func(t *testing.T, got *record.Issue) {
		t.Helper()
		if got.Generation != 3 || got.NextChange != 0 || got.ReadmittedSeq == 0 {
			t.Fatalf("%s after the listing = generation %d, change %d, readmitted at %d; want main's re-entry at generation 3, readmitted", writeChild,
				got.Generation, got.NextChange, got.ReadmittedSeq)
		}
	}
	untouched := func(t *testing.T, got *record.Issue) {
		t.Helper()
		if got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Planning || got.Status != "in_progress" || got.DispatchStatus != "testing" ||
			got.LastDispatchSeq != 1 {
			t.Fatalf("%s after the listing = generation %d, change %d, %s with %s, Dispatch's %s at %d; want it as it stood: no move and no sequence advance",
				writeChild, got.Generation, got.NextChange, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq)
		}
	}
	for _, tc := range []struct {
		name       string
		identity   writeIdentity
		status     string
		seq        int64
		log        []json.RawMessage
		readErr    error
		reads      int
		matched    int64
		child      func(*testing.T, *record.Issue)
		leftOut    *unreadableLog
		fails      string
		reasserted int64
		parked     bool
		laterWrite bool
		wantWrite  *intake.StatusChange
	}{
		{name: "the marked write is the newest status change", identity: openIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), commentEvent(3)}, reads: 1, matched: 2, child: kept(3)},
		{name: "a person's later todo is the newest status change", identity: openIdentity, status: "todo", seq: 4,
			log:   []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", ""), writeEvent(4, "person", "todo", "")},
			reads: 1, matched: 0, child: guarded(4), reasserted: 4},
		{name: "a person's backlog after the listing", identity: openIdentity, status: "todo", seq: 2, laterWrite: true, wantWrite: markedListing,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "person", "backlog", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "the promotion's in_progress after the listing", identity: openIdentity, status: "todo", seq: 2, laterWrite: true, wantWrite: markedListing,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "the status source is read without an identity", identity: noIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write)}, reads: 1, matched: -1, child: guarded(2), reasserted: 2},
		{name: "the status source is read with a matched identity", identity: matchedIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{commentEvent(3)}, reads: 1, matched: 2, child: kept(3)},
		{name: "a parked child's log is not read without an identity", identity: noIdentity, parked: true, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(3, "person", "todo", "")}, reads: 0, matched: -1, child: reentered},
		{name: "a parked child's log is read with an open identity", identity: openLaterIdentity, parked: true, status: "todo", seq: 5,
			log:   []json.RawMessage{writeEvent(3, "person", "testing", ""), writeEvent(4, "daemon", "todo", write), commentEvent(5)},
			reads: 1, matched: 4, child: keptParked(5)},
		{name: "a page the client cannot read", identity: openIdentity, status: "todo", seq: 3,
			readErr: &dispatch.EventLogError{Event: 2, Seq: 3, Err: errors.New("page issue events for " + writeChild + ": non-ascending sequence 3 after 3")},
			reads:   1, matched: 0, child: untouched, leftOut: &unreadableLog{event: 2, seq: 3, cause: "non-ascending sequence 3 after 3"}},
		{name: "a log that does not decode", identity: openIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), json.RawMessage(fmt.Sprintf(
				`{"id":3,"issue_key":%q,"seq":3,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":"todo"}`, writeChild))},
			reads: 1, matched: 0, child: untouched, leftOut: &unreadableLog{event: 2, seq: 3, cause: "decode Dispatch event 2 of 2"}},
		{name: "a refused read fails the listing", identity: openIdentity, status: "todo", seq: 3,
			readErr: &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_QUERY", Message: "invalid query"},
			reads:   1, matched: 0, child: untouched, fails: "invalid query"},
		{name: "a read with no answer fails the listing", identity: openIdentity, status: "todo", seq: 3,
			readErr: &dispatch.TransientError{Err: errors.New("dial tcp 127.0.0.1:1: connect: connection refused")},
			reads:   1, matched: 0, child: untouched, fails: "connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := tc.log
			if tc.laterWrite {
				history = historyAtConfirmedListing(t, tc.identity, write, tc.status, tc.seq, tc.log, nil, tc.wantWrite)
			}
			w, client, logs := writeBoard(t, tc.identity, write, tc.status, tc.seq, history, tc.readErr)
			if tc.parked {
				putOutboxIssue(t, w.pool, w.records, parkedWriteChild())
			}

			err := w.reconcile(context.Background())

			if tc.fails != "" {
				if err == nil || !strings.Contains(err.Error(), writeChild) || !strings.Contains(err.Error(), tc.fails) {
					t.Fatalf("reconcile with the child's log refused = %v; want the listing to fail, naming %s and %q", err, writeChild, tc.fails)
				}
				if got := readIssue(t, w.pool, writeTodo); got != nil {
					t.Fatalf("%s = %+v after the failed listing, want no record", writeTodo, got)
				}
			} else if err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if got := client.logReads[writeChild]; got != tc.reads {
				t.Fatalf("the event log of %s was read %d times, want %d", writeChild, got, tc.reads)
			}
			if len(client.logReads) > 1 || client.logReads[writeRoot] != 0 || client.logReads[writeTodo] != 0 {
				t.Fatalf("the boot read the event logs %v, want %s's alone", client.logReads, writeChild)
			}
			if tc.leftOut != nil {
				applyGivenUpBootSnapshots(t, w, map[string]int64{writeTodo: 1})
			} else if tc.fails == "" {
				applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: tc.seq})
			}
			if got := writeMatchedAt(t, w.pool, write); got != tc.matched {
				t.Fatalf("the identity %s is matched at %d after the listing, want %d", write, got, tc.matched)
			}
			child := readIssue(t, w.pool, writeChild)
			if child == nil {
				t.Fatalf("%s has no record after the listing", writeChild)
			}
			tc.child(t, child)
			if tc.reasserted != 0 {
				want := record.ReassertStatusWrite("in_progress", "todo", tc.reasserted)
				if got := writeReasserts(t, w.pool); len(got) != 1 || got[0] != want {
					t.Fatalf("the re-assert rows of %s after the listing = %+v, want the guard's one write of in_progress back over the todo, %+v",
						writeChild, got, want)
				}
			}
			lines := loggedMessages(t, logs.String(), leftOutLine)
			if tc.leftOut == nil {
				if len(lines) != 0 {
					t.Fatalf("the listing logged %v, want no issue left out", lines)
				}
				return
			}
			if got := readIssue(t, w.pool, writeTodo); got == nil {
				t.Fatalf("%s has no record after the listing left %s out, want the listing to go on and record it", writeTodo, writeChild)
			}
			if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["issue"] != writeChild {
				t.Fatalf("the lines leaving an issue out = %v, want one ERROR line naming %s:\n%s", lines, writeChild, logs.String())
			}
			if line := lines[0]; line["event"] != float64(tc.leftOut.event) || line["seq"] != float64(tc.leftOut.seq) ||
				!strings.Contains(fmt.Sprint(line["error"]), tc.leftOut.cause) {
				t.Fatalf("the line leaving %s out = %v, want event %d (its place in the log), seq %d and the error %q", writeChild, line,
					tc.leftOut.event, tc.leftOut.seq, tc.leftOut.cause)
			}
		})
	}
}

func TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange(t *testing.T) {
	t.Parallel()
	kept := func(seq int64, shown string) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			if got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != shown || got.LastDispatchSeq != seq {
				t.Fatalf("%s after the listing = %s with %s, Dispatch's %s at %d; want its committed close kept, Dispatch's %s at %d",
					writeChild, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, shown, seq)
			}
		}
	}
	applied := func(seq int64, status string) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			if got.Phase != phase.Done || got.Status != status || got.DispatchStatus != status || got.LastDispatchSeq != seq {
				t.Fatalf("%s after the listing = %s with %s, Dispatch's %s at %d; want the listed %s applied at %d",
					writeChild, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, status, seq)
			}
		}
	}
	for _, tc := range []struct {
		name       string
		status     string
		seq        int64
		log        []json.RawMessage
		reads      int
		observed   string
		after      int64
		child      func(*testing.T, *record.Issue)
		laterWrite bool
		wantWrite  *intake.StatusChange
	}{
		{name: "the daemon's own testing is the newest status change", status: "testing", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", "")}, reads: 1, child: kept(2, "testing")},
		{name: "a person's in_progress after the daemon's testing is the newest", status: "in_progress", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", ""), writeEvent(3, "person", "in_progress", "")}, reads: 1, child: applied(3, "in_progress")},
		{name: "a person's in_progress after the listing", status: "testing", seq: 2, laterWrite: true,
			wantWrite: &intake.StatusChange{Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "session", ID: "legion-daemon:CAPTURE"}, DaemonActor: true},
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", ""), writeEvent(3, "person", "in_progress", "")}, reads: 1, child: kept(2, "testing")},
		{name: "the daemon's testing after a person's listed in_progress", status: "in_progress", seq: 2, laterWrite: true,
			wantWrite: &intake.StatusChange{Seq: 2, Changed: true, Actor: dispatch.Actor{Kind: "user", ID: "a-person"}},
			log: []json.RawMessage{writeEvent(2, "person", "in_progress", ""), writeEvent(3, "daemon", "testing", "")}, reads: 1, child: applied(2, "in_progress")},
		{name: "the daemon's testing after a listed comment", status: "testing", seq: 2, laterWrite: true,
			log: []json.RawMessage{commentEvent(2), writeEvent(3, "daemon", "testing", "")}, reads: 1, child: applied(2, "testing")},
		{name: "a person's comment and title edit after the daemon's testing", status: "testing", seq: 4,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", ""), commentEvent(3), editEvent(4, "person", "testing")}, reads: 1, child: kept(4, "testing")},
		{name: "the daemon's title edit after a person's testing", status: "testing", seq: 3,
			log: []json.RawMessage{writeEvent(2, "person", "testing", ""), editEvent(3, "daemon", "testing")}, reads: 1, child: applied(3, "testing")},
		{name: "a person's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "person", "in_progress", ""), writeEvent(4, "person", "testing", "")}, reads: 1, child: applied(4, "testing")},
		{name: "a daemon edit after a person's round trip", status: "testing", seq: 5, observed: "testing", after: 2,
			log:   []json.RawMessage{writeEvent(3, "person", "in_progress", ""), writeEvent(4, "person", "testing", ""), editEvent(5, "daemon", "testing")},
			reads: 1, child: applied(5, "testing")},
		{name: "a person's title edit at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{editEvent(3, "person", "testing")}, reads: 1, child: kept(3, "testing")},
		{name: "a person's same-status write at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{childEvent(3, "person", "testing", "", "")}, reads: 1, child: kept(3, "testing")},
		{name: "a person's comment at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{commentEvent(3)}, reads: 1, child: kept(3, "testing")},
		{name: "a person's round trip beyond a listed edit", status: "testing", seq: 3, observed: "testing", after: 2, laterWrite: true,
			log:   []json.RawMessage{editEvent(3, "person", "testing"), writeEvent(4, "person", "in_progress", ""), writeEvent(5, "person", "testing", "")},
			reads: 1, child: kept(3, "testing")},
		{name: "another session's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "session", "in_progress", ""), writeEvent(4, "session", "testing", "")}, reads: 1, child: kept(4, "testing")},
		{name: "the daemon's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "daemon", "in_progress", ""), writeEvent(4, "daemon", "testing", "")}, reads: 1, child: kept(4, "testing")},
		{name: "a listing of done: no read", status: record.DoneStatus, seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", record.DoneStatus, "")}, reads: 0, child: kept(2, record.DoneStatus)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := uuid.NewString()
			closed := closedWriteChild()
			if tc.after > 0 {
				closed.DispatchStatus, closed.LastDispatchSeq = tc.observed, tc.after
			}
			history := tc.log
			if tc.laterWrite {
				history = historyAtConfirmedListing(t, noIdentity, write, tc.status, tc.seq, tc.log, &closed, tc.wantWrite)
			}
			w, client, logs := writeBoard(t, noIdentity, write, tc.status, tc.seq, history, nil)
			putOutboxIssue(t, w.pool, w.records, closed)

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := client.logReads[writeChild]; got != tc.reads {
				t.Fatalf("the event log of %s was read %d times, want %d", writeChild, got, tc.reads)
			}
			if client.logReads[writeRoot] != 0 || client.logReads[writeTodo] != 0 {
				t.Fatalf("the boot read the event logs %v, want none but %s's", client.logReads, writeChild)
			}
			applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: tc.seq})
			child := readIssue(t, w.pool, writeChild)
			if child == nil {
				t.Fatalf("%s has no record after the listing", writeChild)
			}
			tc.child(t, child)
			if lines := loggedMessages(t, logs.String(), leftOutLine); len(lines) != 0 {
				t.Fatalf("the listing logged %v, want no issue left out", lines)
			}
		})
	}
}

func TestABootListingsRequestNamesThePersonWhoseTodoTheLogShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by, person string
	}{
		{name: "a person's todo", by: "person", person: "a-person"},
		{name: "a session's todo", by: "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", "todo", 2, []json.RawMessage{writeEvent(2, tc.by, "todo", "")}, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 2})
			var pending *record.PendingMergeRead
			if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				pending, err = w.records.PendingMergeRead(ctx, tx, writeChild)
				return err
			}); err != nil {
				t.Fatalf("read the merge read of %s: %v", writeChild, err)
			}
			if pending == nil || pending.Read.Requester != record.RequesterPerson || pending.Read.Person != tc.person {
				t.Fatalf("the merge read of %s after the listing's todo = %+v, want a person's request naming %q", writeChild, pending, tc.person)
			}
		})
	}
}

func TestABootListingsPersonsBacklogConfirmsNeverMergedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by  string
		confirmed bool
	}{
		{name: "a person's backlog", by: "person", confirmed: true},
		{name: "a session's backlog", by: "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", "backlog", 2, []json.RawMessage{writeEvent(2, tc.by, "backlog", "")}, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 2})
			var confirmed bool
			if err := w.pool.QueryRow(context.Background(), `select never_merged_confirmed from issues where key = $1`, writeChild).Scan(&confirmed); err != nil {
				t.Fatalf("read whether %s holds a confirmation that its work never merged: %v", writeChild, err)
			}
			if confirmed != tc.confirmed {
				t.Fatalf("%s after the listing's backlog holds a never-merged confirmation %t, want %t", writeChild, confirmed, tc.confirmed)
			}
		})
	}
}

func TestABootListingsPersonsDoneEndsThatPersonsRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by, withdrawn string
		icebox              bool
	}{
		{name: "the asker's done", by: "person", withdrawn: record.DefectClosedByPerson},
		{name: "another person's done", by: "b-person"},
		{name: "the asker's icebox, then done", by: "person", withdrawn: record.DefectClosedByPerson, icebox: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", "todo", 2, []json.RawMessage{writeEvent(2, "person", "todo", "")}, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())
			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's todo: %v", err)
			}
			applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 2})
			var pending *record.PendingMergeRead
			if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				pending, err = w.records.PendingMergeRead(ctx, tx, writeChild)
				return err
			}); err != nil {
				t.Fatalf("read the merge read of %s: %v", writeChild, err)
			}
			if pending == nil || pending.Read.Requester != record.RequesterPerson {
				t.Fatalf("the merge read of %s after the listing's todo = %+v, want a person's request waiting for it", writeChild, pending)
			}

			listings, seq := 2, int64(3)
			if tc.icebox {
				client.listed[1].Status, client.listed[1].LastSeq = "icebox", seq
				client.logs[writeChild] = []json.RawMessage{writeEvent(seq, "person", "icebox", "")}
				if err := w.reconcile(context.Background()); err != nil {
					t.Fatalf("reconcile the listing's icebox: %v", err)
				}
				applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: seq})
				listings, seq = 3, seq+1
			}
			client.listed[1].Status, client.listed[1].LastSeq = record.DoneStatus, seq
			client.logs[writeChild] = []json.RawMessage{writeEvent(seq, tc.by, record.DoneStatus, "")}
			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}
			applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: seq})

			if got := client.logReads[writeChild]; got != listings {
				t.Fatalf("the event log of %s was read %d times, want once for each of its %d listings", writeChild, got, listings)
			}
			rows, err := w.pool.Query(context.Background(), `select person, withdraw_reason from defects where issue = $1 and kind = 'request' order by id`, writeChild)
			if err != nil {
				t.Fatalf("read the requests of %s: %v", writeChild, err)
			}
			type request struct{ person, withdrawn string }
			requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (request, error) {
				var r request
				return r, row.Scan(&r.person, &r.withdrawn)
			})
			if err != nil {
				t.Fatalf("read the requests of %s: %v", writeChild, err)
			}
			if len(requests) != 1 || requests[0].withdrawn != tc.withdrawn {
				t.Fatalf("the requests of %s after the listing's done = %+v, want one, withdrawn %q", writeChild, requests, tc.withdrawn)
			}
			if requests[0].person != "a-person" {
				t.Fatalf("the request of %s after the listing's done names %q, want a-person, whose todo it was", writeChild, requests[0].person)
			}
		})
	}
}

type personsMoveReads struct {
	record.Store
	openDefects, openPersonRequests atomic.Int64
}

func (s *personsMoveReads) OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]record.Defect, error) {
	s.openDefects.Add(1)
	return s.Store.OpenDefects(ctx, tx, issue)
}

func (s *personsMoveReads) OpenPersonRequests(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	s.openPersonRequests.Add(1)
	return s.Store.OpenPersonRequests(ctx, tx, keys)
}

func TestABootListingReadsWhoseMoveDecidesOnceForTheListing(t *testing.T) {
	t.Parallel()
	reads := &personsMoveReads{Store: record.NewStore()}
	w, client, _ := writeBoardOn(t, reads, noIdentity, "", record.DoneStatus, 2, []json.RawMessage{commentEvent(2)}, nil)
	others := []string{"CAPTURE-872", "CAPTURE-873"}
	for _, key := range append([]string{writeChild}, others...) {
		closed := closedWriteChild()
		closed.Key, closed.Title, closed.DispatchStatus = key, key, record.DoneStatus
		putOutboxIssue(t, w.pool, reads, closed)
	}
	under := writeRoot
	client.listed = append(client.listed,
		dispatch.IssueSummary{Key: others[0], ResolvedRepo: "acme/widgets", Title: others[0], Status: record.DoneStatus, Rank: "D", Parent: &under, LastSeq: 2},
		dispatch.IssueSummary{Key: others[1], ResolvedRepo: "acme/widgets", Title: others[1], Status: record.DoneStatus, Rank: "E", Parent: &under, LastSeq: 2})
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.PutDefect(ctx, tx, record.Defect{Issue: writeChild, Generation: 2, Kind: record.DefectKindRequest, Text: "more work",
			Role: record.RequesterPerson, Person: "a-person", ReportedAt: catchUpClock()})
		return err
	})

	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if got := reads.openDefects.Load(); got != 0 {
		t.Fatalf("the listing read one issue's open defects %d times, want none", got)
	}
	if got := reads.openPersonRequests.Load(); got != 1 {
		t.Fatalf("the listing read the open requests of a person %d times, want once", got)
	}
	for _, key := range append([]string{writeChild}, others...) {
		want := 0
		if key == writeChild {
			want = 1
		}
		if got := client.logReads[key]; got != want {
			t.Fatalf("the event log of %s was read %d times, want %d", key, got, want)
		}
	}
}

func TestABootListingEditDoesNotReuseAPersonsAlreadyAppliedStatusChange(t *testing.T) {
	t.Parallel()
	w, _, _ := writeBoard(t, noIdentity, "", "testing", 3, nil, nil)
	closed := closedWriteChild()
	closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
	putOutboxIssue(t, w.pool, w.records, closed)
	board := newLiveDispatch(t, "CAPTURE")
	board.show(writeRoot, "in_progress")
	board.place(writeChild, "in_progress", writeRoot, false)
	board.show(writeTodo, "todo")
	board.retainStatusChange(writeChild, 2, "testing", writeRoot, false)
	board.retainIssueUpdate(writeChild, 3, "testing", writeRoot, false, "title")
	board.listing()
	w.dispatch = dispatch.New(board.url, api.DaemonAPIVersion(), nil)

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile the HTTP listing and event history: %v", err)
	}
	applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 3})

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" || got.LastDispatchSeq != 3 {
		t.Fatalf("the listing's title edit reused an already applied person's status change: got %+v; want committed done with Dispatch's testing at 3", got)
	}
}

const serverErrorLine = "workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error"

type retryDispatch struct {
	*eventLogDispatch
	fail   error
	onRead func(key string)
}

func (d *retryDispatch) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := d.eventLogDispatch.EventsAfter(ctx, key, after)
	if d.onRead != nil {
		d.onRead(key)
	}
	if d.fail != nil {
		return nil, d.fail
	}
	return events, err
}

func retried(t *testing.T, w *workflowRuntime) {
	t.Helper()
	const initial = 10 * time.Millisecond
	withReads(func(reads *repositoryReadBounds) {
		reads.retry = bootprobe.Retry{Initial: initial, Max: 4 * initial}
	})(w)
	w.installs = &installations{}
	var mu sync.Mutex
	var waits []time.Duration
	w.recheckAfter = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return time.After(d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.refreshRepositories(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the refresher to stop", done)
	}()
	testwait.Eventually(t, "the retry after the boot owing no read", func() bool { return !w.owesListedWrites() })
	mu.Lock()
	defer mu.Unlock()
	if len(waits) == 0 || waits[0] != initial {
		t.Fatalf("the refresher asked its clock for %v, want the retry's first %s first", waits, initial)
	}
}

func rootLogEvent(seq int64, writeID string) json.RawMessage {
	if writeID == "" {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":"message.created","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"body":"a note"}}`,
			seq, writeRoot, seq))
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeRoot, "seq": seq, "type": "issue.updated", "notify": true,
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(writeRoot)},
		"payload": map[string]any{"key": writeRoot, "status": "todo", "title": writeRoot, "rank": "A", "labels": []string{dispatch.LegionLabel},
			"resolved_repo": "acme/widgets", "external_links": []any{}, "changed": []string{"status"}, "write_id": writeID}})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestTheRetryAfterTheBootTakesAnIssueTheListingLeftOutOnAServerError(t *testing.T) {
	t.Parallel()
	write := uuid.NewString()
	internal := &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}
	untouched := func(t *testing.T, w *workflowRuntime, key string, at phase.Phase, status string) {
		t.Helper()
		if got := readIssue(t, w.pool, key); got == nil || got.Phase != at || got.Status != status || got.LastDispatchSeq != 1 {
			t.Fatalf("%s after the boot = %+v, want it as it stood, in %s with %s at sequence 1", key, got, at, status)
		}
		if !w.owesListedWrites() {
			t.Fatalf("the retry after the boot owes no read after the boot left %s out", key)
		}
	}

	t.Run("a 5xx on the child's log", func(t *testing.T) {
		w, client, logs := writeBoard(t, openIdentity, write, "todo", 3, []json.RawMessage{writeEvent(2, "daemon", "todo", write), commentEvent(3)},
			&dispatch.Error{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "database unavailable"})
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile with a 5xx on the child's log = %v, want the boot to end", err)
		}
		applyGivenUpBootSnapshots(t, w, map[string]int64{writeTodo: 1})
		if got := readIssue(t, w.pool, writeTodo); got == nil {
			t.Fatalf("%s has no record after the listing left %s out, want the listing to go on and record it", writeTodo, writeChild)
		}
		untouched(t, w, writeChild, phase.Planning, "in_progress")
		if got := writeMatchedAt(t, w.pool, write); got != 0 {
			t.Fatalf("the identity %s is matched at %d after the boot, want it open", write, got)
		}
		if lines := loggedMessages(t, logs.String(), serverErrorLine); len(lines) != 1 || lines[0]["level"] != "ERROR" ||
			lines[0]["issue"] != writeChild || lines[0]["status"] != float64(http.StatusServiceUnavailable) || lines[0]["code"] != "DATABASE_UNAVAILABLE" {
			t.Fatalf("the lines leaving an issue out on a 5xx = %v, want one ERROR line naming %s, 503 and DATABASE_UNAVAILABLE:\n%s", lines, writeChild,
				logs.String())
		}
		client.logErrs[writeChild] = nil

		retried(t, w)

		if got := readIssue(t, w.pool, writeChild); got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Planning || got.Status != "in_progress" ||
			got.DispatchStatus != "todo" || got.LastDispatchSeq != 3 {
			t.Fatalf("%s after the retry = %+v, want its change 2 in planning with in_progress, Dispatch's todo at 3", writeChild, got)
		}
		if got := writeMatchedAt(t, w.pool, write); got != 2 {
			t.Fatalf("the identity %s is matched at %d after the retry, want the marked write's 2", write, got)
		}
		if got := client.logReads[writeChild]; got != 2 {
			t.Fatalf("the event log of %s was read %d times, want twice: the boot's and the retry's", writeChild, got)
		}
	})

	t.Run("a 5xx on every log read that clears after the boot", func(t *testing.T) {
		w, client, _ := writeBoard(t, openIdentity, write, "todo", 4,
			[]json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", ""), writeEvent(4, "person", "todo", "")}, nil)
		reads := &retryDispatch{eventLogDispatch: client, fail: internal}
		w.dispatch = reads
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile with a 5xx on every log read = %v, want the boot to end", err)
		}
		untouched(t, w, writeChild, phase.Planning, "in_progress")
		reads.fail = nil

		retried(t, w)

		if got := readIssue(t, w.pool, writeChild); got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Planning || got.Status != "in_progress" ||
			got.DispatchStatus != "todo" || got.LastDispatchSeq != 4 || got.ReadmittedGeneration != 0 || got.ReadmittedSeq != 0 {
			t.Fatalf("%s after the retry = %+v, want the person's todo at 4 applied down main's path, where the guard keeps its change 2 in planning "+
				"with in_progress, Dispatch's todo at 4, not readmitted", writeChild, got)
		}
		if got, want := writeReasserts(t, w.pool), record.ReassertStatusWrite("in_progress", "todo", 4); len(got) != 1 || got[0] != want {
			t.Fatalf("the re-assert rows of %s after the retry = %+v, want the guard's one write of in_progress back over the todo at 4, %+v",
				writeChild, got, want)
		}
		if got := writeMatchedAt(t, w.pool, write); got != 0 {
			t.Fatalf("the identity %s is matched at %d after the retry, want it open: the todo is the person's", write, got)
		}
	})

	t.Run("the write's own event applies while the retry reads the log", func(t *testing.T) {
		w, client, _ := writeBoard(t, noIdentity, write, "in_progress", 1, nil, nil)
		putOutboxIssue(t, w.pool, w.records, record.Issue{Key: writeRoot, Tree: writeRoot, Project: "CAPTURE", Title: writeRoot, Phase: phase.Verifying,
			Generation: 2, NextChanges: 1, Status: "testing", DispatchStatus: "testing", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		rootWrite := uuid.NewString()
		if _, err := w.pool.Exec(context.Background(), `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values ($1, $2, 900002, 1)`,
			rootWrite, writeRoot); err != nil {
			t.Fatalf("keep the identity of %s's change's todo write: %v", writeRoot, err)
		}
		marked := rootLogEvent(20, rootWrite)
		client.logs[writeRoot] = []json.RawMessage{marked, rootLogEvent(30, "")}
		client.listed[0] = dispatch.IssueSummary{Key: writeRoot, ResolvedRepo: "acme/widgets", Title: writeRoot, Status: "todo", Rank: "A", HandedOver: true,
			LastSeq: 30}
		reads := &retryDispatch{eventLogDispatch: client, fail: internal}
		w.dispatch = reads
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile with a 5xx on every log read = %v, want the boot to end", err)
		}
		untouched(t, w, writeRoot, phase.Verifying, "testing")
		event, _, err := intake.DecodeDispatchEvent("CAPTURE", writeRoot, marked)
		if err != nil {
			t.Fatalf("decode the marked write's event: %v", err)
		}
		reads.fail = nil
		reads.onRead = func(key string) {
			if key != writeRoot {
				return
			}
			reads.onRead = nil
			if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", "root-marked-20", event, w.handlers...); err != nil {
				t.Errorf("apply the marked write's event while the retry reads the log: %v", err)
			}
		}

		retried(t, w)

		if got := readIssue(t, w.pool, writeRoot); got.Phase != phase.Verifying || got.Status != "testing" || got.DispatchStatus != "todo" ||
			got.LastDispatchSeq != 30 {
			t.Fatalf("%s after the retry = %+v, want it in verifying with testing, Dispatch's todo recorded at 30", writeRoot, got)
		}
		if got := writeMatchedAt(t, w.pool, rootWrite); got != 20 {
			t.Fatalf("the identity %s is matched at %d after the retry, want the write's own 20", rootWrite, got)
		}
	})

	t.Run("a 5xx on a closed child's log", func(t *testing.T) {
		w, client, logs := writeBoard(t, noIdentity, write, "testing", 2, []json.RawMessage{writeEvent(2, "daemon", "testing", "")},
			&dispatch.Error{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "database unavailable"})
		putOutboxIssue(t, w.pool, w.records, closedWriteChild())
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile with a 5xx on the closed child's log = %v, want the boot to end", err)
		}
		untouched(t, w, writeChild, phase.Done, record.DoneStatus)
		if lines := loggedMessages(t, logs.String(), serverErrorLine); len(lines) != 1 || lines[0]["issue"] != writeChild {
			t.Fatalf("the lines leaving an issue out on a 5xx = %v, want one naming %s:\n%s", lines, writeChild, logs.String())
		}
		client.logErrs[writeChild] = nil

		retried(t, w)

		if got := readIssue(t, w.pool, writeChild); got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" ||
			got.LastDispatchSeq != 2 {
			t.Fatalf("%s after the retry = %+v, want its committed close kept, Dispatch's testing at 2", writeChild, got)
		}
		if got := client.logReads[writeChild]; got != 2 {
			t.Fatalf("the event log of %s was read %d times, want twice: the boot's and the retry's", writeChild, got)
		}
	})
}

func liveChildStatusEvent(seq int64, by, status, changed string) json.RawMessage {
	actor := map[string]string{"kind": "user", "id": "a-person"}
	if by == "daemon" {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(writeChild)}
	}
	payload := map[string]any{
		"key": writeChild, "status": status, "title": writeChild, "parent": writeRoot,
		"rank": "B", "resolved_repo": "acme/widgets", "external_links": []any{},
	}
	if changed != "" {
		payload["changed"] = []string{changed}
	}
	raw, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": writeChild, "project": "CAPTURE", "seq": seq,
		"type": "issue.updated", "actor": actor, "notify": true, "payload": payload,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestARetryListingEditDoesNotReplayAPersonsAppliedMove(t *testing.T) {
	t.Parallel()
	internal := &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}
	away := liveChildStatusEvent(3, "person", "in_progress", "status")
	back := liveChildStatusEvent(4, "person", "testing", "status")
	edit := liveChildStatusEvent(5, "person", "testing", "title")
	w, client, _ := writeBoard(t, noIdentity, "", "testing", 5, []json.RawMessage{away, back, edit}, nil)
	closed := closedWriteChild()
	closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
	putOutboxIssue(t, w.pool, w.records, closed)
	reads := &retryDispatch{eventLogDispatch: client, fail: internal}
	w.dispatch = reads
	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile with a 5xx on the child's log = %v, want the boot to end", err)
	}
	awayEvent, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, away)
	if err != nil {
		t.Fatalf("decode away event: %v", err)
	}
	backEvent, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, back)
	if err != nil {
		t.Fatalf("decode back event: %v", err)
	}
	reads.fail = nil
	reads.onRead = func(key string) {
		if key != writeChild {
			return
		}
		reads.onRead = nil
		if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", "child-person-away-3", awayEvent, w.handlers...); err != nil {
			t.Errorf("apply away event: %v", err)
			return
		}
		if _, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", "child-person-back-4", backEvent, w.handlers...); err != nil {
			t.Errorf("apply back event: %v", err)
			return
		}
		mid := readIssue(t, w.pool, writeChild)
		if mid == nil || mid.Status != "testing" || mid.DispatchStatus != "testing" || mid.LastDispatchSeq != 4 {
			t.Errorf("precondition after live round trip = %+v, want status testing at 4", mid)
			return
		}
		mid.Phase, mid.Status = phase.Done, record.DoneStatus
		putOutboxIssue(t, w.pool, w.records, *mid)
	}

	retried(t, w)

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" || got.LastDispatchSeq != 5 {
		t.Fatalf("the retry's title edit at 5 replayed the already-applied person round trip at 4 over a newer close: got %+v; want committed done with Dispatch's testing at 5", got)
	}
}

func TestABootListingOfAClosedChildReadsAcrossAnEventPageBoundary(t *testing.T) {
	t.Parallel()

	t.Run("daemon testing on page 2 keeps committed done", func(t *testing.T) {
		w, _, _ := writeBoard(t, noIdentity, "", "testing", 203, nil, nil)
		putOutboxIssue(t, w.pool, w.records, closedWriteChild())
		board := newLiveDispatch(t, "CAPTURE")
		board.show(writeRoot, "in_progress")
		board.place(writeChild, "in_progress", writeRoot, false)
		board.show(writeTodo, "todo")
		for seq := int64(2); seq <= 201; seq++ {
			board.retainIssueUpdate(writeChild, seq, "retro", writeRoot, false, "title")
		}
		board.retainStatusChange(writeChild, 202, "testing", writeRoot, true)
		board.retainIssueUpdate(writeChild, 203, "testing", writeRoot, false, "title")
		board.listing()
		w.dispatch = dispatch.New(board.url, api.DaemonAPIVersion(), nil)

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile across page boundary: %v", err)
		}
		applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 203})
		got := readIssue(t, w.pool, writeChild)
		if got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" || got.LastDispatchSeq != 203 {
			t.Fatalf("page-2 daemon testing replaced committed done: got %+v", got)
		}
	})

	t.Run("person round trip across page boundary applies testing", func(t *testing.T) {
		w, _, _ := writeBoard(t, noIdentity, "", "testing", 204, nil, nil)
		closed := closedWriteChild()
		closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
		putOutboxIssue(t, w.pool, w.records, closed)
		board := newLiveDispatch(t, "CAPTURE")
		board.show(writeRoot, "in_progress")
		board.place(writeChild, "in_progress", writeRoot, false)
		board.show(writeTodo, "todo")
		for seq := int64(3); seq <= 202; seq++ {
			board.retainIssueUpdate(writeChild, seq, "testing", writeRoot, false, "title")
		}
		board.retainStatusChange(writeChild, 203, "in_progress", writeRoot, false)
		board.retainStatusChange(writeChild, 204, "testing", writeRoot, false)
		board.listing()
		w.dispatch = dispatch.New(board.url, api.DaemonAPIVersion(), nil)

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile person round trip across page boundary: %v", err)
		}
		applyGivenUpBootSnapshots(t, w, map[string]int64{writeChild: 204})
		got := readIssue(t, w.pool, writeChild)
		if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 204 {
			t.Fatalf("page-2 person round trip did not apply testing: got %+v", got)
		}
	})
}
