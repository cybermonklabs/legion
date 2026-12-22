package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

// The board of the boot listing's preparation of a recorded issue's write (listedWrite): the root
// writeRoot works in implementing, and its child writeChild stands in planning on its next change
// 2, which admission promoted, the record at Dispatch sequence 1 with testing shown. The store
// keeps the identity of the change's own todo write as each case says (writeIdentity).
// writeTodo is a labelled todo root the daemon does not record, which every listing records, so a
// listing that leaves the child out is seen to go on with the rest.
const writeRoot, writeChild, writeTodo = "CAPTURE-870", "CAPTURE-871", "CAPTURE-880"

// writeIdentity is what the store keeps of the identity of the child's change's todo write.
type writeIdentity int

const (
	// noIdentity: the store keeps none.
	noIdentity writeIdentity = iota
	// openIdentity: one read at the record's sequence 1 and not matched (record.Store.OpenStatusWrites).
	openIdentity
	// matchedIdentity: one the consumer matched at 2, the sequence of its event, which the record
	// took then, with Dispatch's todo.
	matchedIdentity
	// openLaterIdentity: one read at 3 and not matched, where the outbox read the issue once a
	// person had moved the child to backlog at 2 and back to testing at 3: open over
	// parkedWriteChild, which took the backlog alone (record.Store.OpenStatusWrites).
	openLaterIdentity
)

func writeEvent(seq int64, by, status, writeID string) json.RawMessage {
	return childEvent(seq, by, status, writeID, "status")
}

// editEvent is one issue.updated event of the child's Dispatch event log at seq, by the daemon's
// own session where by is "daemon" and by a person otherwise, that changed the child's title and
// left it at status: no status change (intake.StatusChange.Changed).
func editEvent(seq int64, by, status string) json.RawMessage {
	return childEvent(seq, by, status, "", "title")
}

// childEvent leaves the child at status, names the changed field, and carries writeID where set.
// The bearer fixtures distinguish an unnamed person-scoped write, a named personal status write
// and a session whose owner is named but whose credential proves no personal write.
func childEvent(seq int64, by, status, writeID, changed string) json.RawMessage {
	actor := map[string]string{"kind": "user", "id": "a-person"}
	switch by {
	case "daemon":
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(writeChild)}
	case "session":
		actor = map[string]string{"kind": "session", "id": "ses_worker"}
	case "controller":
		actor = map[string]string{"kind": "session", "id": "ses_controller"}
	case "b-person":
		actor = map[string]string{"kind": "user", "id": "b-person"}
	case "person-token":
		actor = map[string]string{"kind": "session", "id": "ses_persons_token"}
	case "person-bearer", "session-with-owner":
		actor = map[string]string{"kind": "session", "id": "person-cli", "owner": "a-person"}
	}
	typ := "issue.updated"
	if status == record.DoneStatus && (by == "person-bearer" || by == "session-with-owner") {
		typ = "issue.closed"
	}
	payload := map[string]any{"key": writeChild, "status": status, "title": writeChild, "external_links": []any{}}
	switch {
	case by == "controller":
		payload["status_rights"] = true
		payload["status_role"] = "controller"
	case by == "daemon" && changed == "status":
		payload["status_rights"] = true
	case by == "person-token":
		payload["by_person"] = true
	case by == "person-bearer":
		payload["status_by_person"] = true
	}
	if changed != "" {
		payload["changed"] = []string{changed}
	}
	if writeID != "" {
		payload["write_id"] = writeID
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeChild, "seq": seq, "type": typ, "actor": actor, "notify": true,
		"payload": payload})
	if err != nil {
		panic(err)
	}
	return raw
}

// commentEvent is a person's comment on the child at seq, which changes no status.
func commentEvent(seq int64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"type":"message.created","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":{"body":"a note"}}`,
		seq, writeChild, seq))
}

// writeBoard is a daemon over the board, whose Dispatch lists the root at sequence 1, the child at
// status and seq, and writeTodo, and serves the child's event log as log, or fails its read with
// readErr where that is set. identity says what the store keeps, under writeID. The daemon logs
// JSON to the buffer it returns. The test puts the identity in the store itself: it tests the
// listing's preparation, not the HTTP write.
func writeBoard(t *testing.T, identity writeIdentity, writeID, status string, seq int64, log []json.RawMessage, readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	return writeBoardOn(t, record.NewStore(), identity, writeID, status, seq, log, readErr)
}

// writeBoardOn is writeBoard whose daemon, engine and admission read and write through records.
func writeBoardOn(t *testing.T, records record.Store, identity writeIdentity, writeID, status string, seq int64, log []json.RawMessage,
	readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers := bootClaimConsumers(t, pool)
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
	}, client, logs
}

// closedWriteChild is writeChild as the record holds it once its checks close committed and before
// it applied Dispatch's echo of the testing the daemon wrote at its entry to verifying, or of the
// close: at phase done with the done status, Dispatch's retro at sequence 1. A test puts it over the
// child writeBoard records.
func closedWriteChild() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: "retro", Rank: "B", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

// parkedWriteChild is writeChild as the record holds it once it took a person's backlog at
// sequence 2 from planning on its next change 2, as workflow's leave and admission's observation
// write it: at phase done with the backlog, out of the workflow and holding no close. A test puts
// it over the child writeBoard records.
func parkedWriteChild() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, NextChange: 2, NextChanges: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "B", LastDispatchSeq: 2,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

// writeMatchedAt is the sequence the identity writeID is matched at, 0 while it is not, and -1
// where the store keeps none.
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

// writeReasserts is every re-assert status row (record.ReassertStatusRow) the outbox holds for the
// child, oldest first: the status of its running change written back over a todo that the
// running-child guard keeps that change through (workflow's keepNextChange).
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

// The boot listing's preparation gives a recorded issue's listed fact the write id of the newest
// status change of the issue's Dispatch event log after the record's sequence and at or below the
// listing's (listedWrite), with that change's sequence, so admission and the engine take a listed
// todo that is a next change's own todo write as they take that write's event: with no move, and
// the identity matched at the write's sequence (workflow's ownNextChangeWrite). Every newer listing
// of an issue in the workflow reads from the record's sequence through the log's current end,
// even when the listed status matches or no identity is open, because a close can
// commit before the prepared fact applies. The listing's sequence bounds status-change selection,
// not that read. TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange holds the read
// of a record that already holds a close committed. Each case runs the whole boot reconcile, with
// a fake Dispatch:
//
//   - the marked write is the newest status change (a comment after it): the identity is matched at
//     the write's sequence and the child stays at its generation in planning;
//   - a person's todo after the write and the promotion's in_progress is the newest: no write id, so
//     main's path, where the running-child guard keeps the child's running change (workflow's
//     ReenterChild and keepNextChange): the child stays on its change 2 at generation 2 in planning,
//     the record takes Dispatch's todo at the listing's sequence, one row writes in_progress back
//     over the todo, and the identity stays open. A request never starts a new run, and a newer
//     todo after the boot re-asserts the running change's status with its generation and its
//     change unchanged, so the child is not re-entered at generation 3, which would run a new
//     generation that is no change;
//   - the log moved past the listing: a person's backlog, or the promotion's in_progress, came after
//     the listing's sequence, so the write is still the newest the listing shows, and it is matched;
//     read past the listing, the later change named no write and the listed todo took main's path
//     as a person's todo (TestABootListingBeforeAPersonsLaterMoveTakesTheMarkedWrite in
//     internal/admit drives the prepared fact through admission and the person's move after it);
//   - with no identity or an identity already matched, the log is read, and the listing takes
//     main's path: the guard's kept change with its status written back over the todo, as above,
//     and an edit respectively;
//   - a parked child whose listing shows Todo needs the actual writer from the log even if no
//     marked write is open. A person's Todo re-enters the child. The daemon's own marked write
//     from an earlier change instead leaves it parked, with its write matched at its sequence;
//   - a page the client cannot read (an *dispatch.EventLogError) and a log the daemon cannot decode:
//     the child is left out of admission's decision, its record and its identity as they stand, with
//     one ERROR line naming it, the event's place in the log and its sequence, and the listing goes
//     on, recording writeTodo; fallen through to main's path, the listed todo was taken as a
//     person's todo;
//   - a read Dispatch refused with a 4xx, and a read no answer came back to (a transport failure),
//     fail the listing, naming the child, and record nothing.
func TestTheBootListingNamesTheWriteOfItsNewestStatusChange(t *testing.T) {
	t.Parallel()
	write := uuid.NewString()
	// kept is the child as the listing must leave it where it takes the listed todo as the write's
	// own: at its change's generation in planning, with Dispatch's todo at seq.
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
	// guarded is the child as the listing must leave it where the listed todo is no write of the
	// daemon's and the running-child guard keeps the change (workflow's keepNextChange): at its
	// change's generation in planning, with Dispatch's todo at seq, and not readmitted. The case's
	// reasserted names the write of in_progress back over that todo.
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
	// keptParked is the child as the listing must leave it where it takes the listed todo as the
	// write's own over parkedWriteChild: parked at done with the backlog at its change's
	// generation, with Dispatch's todo at seq.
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
		name     string
		identity writeIdentity
		status   string
		seq      int64
		log      []json.RawMessage
		readErr  error
		reads    int
		matched  int64
		child    func(*testing.T, *record.Issue)
		// leftOut is the line that leaves the child out, its event and seq, for an unreadable log.
		leftOut *unreadableLog
		// fails is what a failed listing's error says beside the child's key.
		fails string
		// reasserted is the sequence of the listed todo the running-child guard writes in_progress
		// back over (workflow's keepNextChange), 0 where the case asserts no such write.
		reasserted int64
		// parked puts parkedWriteChild over the child writeBoard records.
		parked bool
	}{
		{name: "the marked write is the newest status change", identity: openIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), commentEvent(3)}, reads: 1, matched: 2, child: kept(3)},
		{name: "a person's later todo is the newest status change", identity: openIdentity, status: "todo", seq: 4,
			log:   []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", ""), writeEvent(4, "person", "todo", "")},
			reads: 1, matched: 0, child: guarded(4), reasserted: 4},
		{name: "a person's backlog after the listing", identity: openIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "person", "backlog", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "the promotion's in_progress after the listing", identity: openIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "the status source is read without an identity", identity: noIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write)}, reads: 1, matched: -1, child: guarded(2), reasserted: 2},
		{name: "the status source is read with a matched identity", identity: matchedIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{commentEvent(3)}, reads: 1, matched: 2, child: kept(3)},
		{name: "a parked child's Todo source is read without an identity", identity: noIdentity, parked: true, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(3, "person", "todo", "")}, reads: 1, matched: -1, child: reentered},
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
			w, client, logs := writeBoard(t, tc.identity, write, tc.status, tc.seq, tc.log, tc.readErr)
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

// The boot listing's preparation reads the event log of a recorded child that holds a close
// committed, phase done with the done status, whatever identity the store keeps of it, wherever its
// listing is newer than the record and shows another status (listedWrite), and the listed fact
// takes from the newest status change at or below the listing's sequence whether the daemon made
// it (intake.StatusChange.DaemonActor). The engine then takes a listed phase status the daemon wrote
// before the close as that status's own echo, keeping the close (workflow's echoUnderClose), and
// applies a person's change. The store keeps no identity of the child, and each case runs the whole
// boot reconcile, with a fake Dispatch whose consumer stands caught up, so admission applies the
// listing at once:
//
//   - the daemon's own testing is the newest status change: the record keeps its done, with
//     Dispatch's testing at the listing's sequence;
//   - a person's in_progress after it is the newest: the record takes in_progress;
//   - the log moved past the listing: a person's in_progress after the listing's sequence leaves the
//     daemon's testing the newest the listing shows, so the done is kept, and the daemon's testing
//     after a person's listed in_progress, or after a comment the listing shows, gives the listing
//     no daemon author, so the listed status applies;
//   - an event of another kind after the change, by the other author: a person's comment and title
//     edit after the daemon's testing keep the done, and the daemon's title edit after a person's
//     testing, the very status the daemon's echo would show, applies the person's testing;
//   - a person moves away from the last observed testing and back: the record takes testing,
//     including when a later ordinary edit advances the listing; equality of the endpoint statuses
//     does not erase the two actual moves;
//   - with testing already observed, a title edit, comment or same-status write alone keeps done;
//     later person moves beyond the listing confer no authority, and another session's round trip
//     keeps its existing equality behavior rather than becoming a person's move;
//   - a listing of done shows the record's own status: no read, and the record takes Dispatch's done.
func TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange(t *testing.T) {
	t.Parallel()
	// kept is the child as the listing leaves it where the engine keeps the committed close: at
	// phase done with the done status, Dispatch's shown recorded at seq.
	kept := func(seq int64, shown string) func(*testing.T, *record.Issue) {
		return func(t *testing.T, got *record.Issue) {
			t.Helper()
			if got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != shown || got.LastDispatchSeq != seq {
				t.Fatalf("%s after the listing = %s with %s, Dispatch's %s at %d; want its committed close kept, Dispatch's %s at %d",
					writeChild, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, shown, seq)
			}
		}
	}
	// applied is the child as the listing leaves it where it applies the listed status as any
	// status it shows: the record takes it, with Dispatch's at seq.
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
		name     string
		status   string
		seq      int64
		log      []json.RawMessage
		reads    int
		observed string
		after    int64
		child    func(*testing.T, *record.Issue)
	}{
		{name: "the daemon's own testing is the newest status change", status: "testing", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", "")}, reads: 1, child: kept(2, "testing")},
		{name: "a person's in_progress after the daemon's testing is the newest", status: "in_progress", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", ""), writeEvent(3, "person", "in_progress", "")}, reads: 1, child: applied(3, "in_progress")},
		{name: "a person's in_progress after the listing", status: "testing", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing", ""), writeEvent(3, "person", "in_progress", "")}, reads: 1, child: kept(2, "testing")},
		{name: "the daemon's testing after a person's listed in_progress", status: "in_progress", seq: 2,
			log: []json.RawMessage{writeEvent(2, "person", "in_progress", ""), writeEvent(3, "daemon", "testing", "")}, reads: 1, child: applied(2, "in_progress")},
		{name: "the daemon's testing after a listed comment", status: "testing", seq: 2,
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
		{name: "a person's round trip beyond a listed edit", status: "testing", seq: 3, observed: "testing", after: 2,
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
			w, client, logs := writeBoard(t, noIdentity, uuid.NewString(), tc.status, tc.seq, tc.log, nil)
			closed := closedWriteChild()
			if tc.after > 0 {
				closed.DispatchStatus, closed.LastDispatchSeq = tc.observed, tc.after
			}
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
		requester        claim.Role
	}{
		{name: "a person's todo", by: "person", person: "a-person", requester: record.RequesterPerson},
		{name: "a person's bearer todo", by: "person-bearer", person: "a-person", requester: record.RequesterPerson},
		{name: "the controller's todo", by: "controller", requester: claim.RoleController},
		{name: "an unstamped session with an owner", by: "session-with-owner"},
		{name: "an unproven session's todo", by: "session"},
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
			var pending *record.PendingMergeRead
			if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				pending, err = w.records.PendingMergeRead(ctx, tx, writeChild)
				return err
			}); err != nil {
				t.Fatalf("read the merge read of %s: %v", writeChild, err)
			}
			if tc.requester == "" {
				if pending != nil {
					t.Fatalf("the merge read of %s after an unproven session's Todo = %+v, want none", writeChild, pending)
				}
				return
			}
			if pending == nil || pending.Read.Requester != tc.requester || pending.Read.Person != tc.person {
				t.Fatalf("the merge read of %s after the listing's Todo = %+v, want requester %q and person %q", writeChild, pending, tc.requester, tc.person)
			}
		})
	}
}

// A person's backlog that the boot listing shows on a closed child whose merge the record cannot
// prove confirms that the work never merged (workflow's closedHistoryMove), as the backlog's own
// event would: the listing names the person whose status change the issue's event log shows
// (listedWrite), and takes a person's backlog through a person-scoped token, which names the
// token's session, as a person's. A session's backlog names nobody and confirms nothing.
func TestABootListingsPersonsBacklogConfirmsNeverMergedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by  string
		confirmed bool
	}{
		{name: "a person's backlog", by: "person", confirmed: true},
		{name: "a person's backlog through a person-scoped token", by: "person-token", confirmed: true},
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

// A person's done that the boot listing shows ends the request that person's own todo left waiting
// for the closed child's merge read, as the done's own event would: the listing names the person
// whose status change the issue's event log shows (listedWrite), and only the asker's own done ends
// a person's request with no pull request (workflow's doneOnClosed). Another person's done leaves
// it open. The asker's icebox and then done, the act a close's message tells the asker to take
// (workflow's requestLeftOpen), ends it too, though the record holds done when the done is listed.
func TestABootListingsPersonsDoneEndsThatPersonsRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by, withdrawn string
		icebox              bool
	}{
		{name: "the asker's done", by: "person", withdrawn: record.DefectClosedByPerson},
		{name: "the asker's bearer done", by: "person-bearer", withdrawn: record.DefectClosedByPerson},
		{name: "an unstamped session with an owner", by: "session-with-owner"},
		{name: "another person's done", by: "b-person"},
		{name: "the asker's icebox, then done", by: "person", withdrawn: record.DefectClosedByPerson, icebox: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", "todo", 2, []json.RawMessage{writeEvent(2, "person", "todo", "")}, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())
			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's todo: %v", err)
			}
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
				listings, seq = 3, seq+1
			}
			client.listed[1].Status, client.listed[1].LastSeq = record.DoneStatus, seq
			client.logs[writeChild] = []json.RawMessage{writeEvent(seq, tc.by, record.DoneStatus, "")}
			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}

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

func TestABootListingTakesAPersonsBearerCloseOfAVerifyingChild(t *testing.T) {
	t.Parallel()
	w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2,
		[]json.RawMessage{writeEvent(2, "person-bearer", record.DoneStatus, "")}, nil)
	child := closedWriteChild()
	child.Phase, child.Status, child.DispatchStatus = phase.Verifying, "testing", "testing"
	putOutboxIssue(t, w.pool, w.records, child)

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if got := client.logReads[writeChild]; got != 1 {
		t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
	}
	if got := readIssue(t, w.pool, writeChild); got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Fatalf("after the listing, the child = %+v, want it closed", got)
	}
	if got := writeReasserts(t, w.pool); len(got) != 0 {
		t.Fatalf("the daemon queued set-backs of a person's done: %+v", got)
	}
}

func TestABootListingJudgesTheNamedRequestersBearerClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, requester string
		taken           bool
	}{
		{"same requester", "a-person", true},
		{"same requester with ASCII capitals and surrounding space", " A-PERSON\t", true},
		{"another person", "b-person", false},
		{"a different login with a Unicode long s", "a-perſon", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2,
				[]json.RawMessage{writeEvent(2, "person-bearer", record.DoneStatus, "")}, nil)
			child := readIssue(t, w.pool, writeChild)
			if child == nil {
				t.Fatalf("%s has no record before the listing", writeChild)
			}
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				id, err := records.PutDefect(ctx, tx, record.Defect{
					Issue: writeChild, Generation: child.Generation, CarriedBy: child.Generation,
					Kind: record.DefectKindRequest, Text: "more work", Role: record.RequesterPerson,
					Person: tc.requester, ReportedAt: catchUpClock(),
				})
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `update issues set next_change_request_id = $2 where key = $1`, writeChild, id)
				return err
			})
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			got := readIssue(t, w.pool, writeChild)
			if got == nil {
				t.Fatalf("%s has no record after the listing", writeChild)
			}
			if done := got.Phase == phase.Done && got.Status == record.DoneStatus; done != tc.taken {
				t.Fatalf("after a-person's done with requester %q the child is %s at %s; want close taken: %t",
					tc.requester, got.Phase, got.Status, tc.taken)
			}
			if reasserts := writeReasserts(t, w.pool); (len(reasserts) == 0) != tc.taken {
				t.Fatalf("after a-person's done with requester %q set-backs = %+v; want close taken: %t", tc.requester, reasserts, tc.taken)
			}
		})
	}
}

// personsMoveReads counts the listing's authority reads and the targeted request lookup
// that a resulting new change needs to publish its close decision.
type personsMoveReads struct {
	record.Store
	openDefects, openPersonRequests           atomic.Int64
	carriedRequests, unrelatedCarriedRequests atomic.Int64
}

func (s *personsMoveReads) OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]record.Defect, error) {
	s.openDefects.Add(1)
	return s.Store.OpenDefects(ctx, tx, issue)
}

func (s *personsMoveReads) OpenPersonRequests(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	s.openPersonRequests.Add(1)
	return s.Store.OpenPersonRequests(ctx, tx, keys)
}

func (s *personsMoveReads) OpenCarriedPersonRequest(ctx context.Context, tx pgx.Tx, issue string, generation uint64, requestID int64) (*record.Defect, error) {
	s.carriedRequests.Add(1)
	if issue != writeChild {
		s.unrelatedCarriedRequests.Add(1)
	}
	return s.Store.OpenCarriedPersonRequest(ctx, tx, issue, generation, requestID)
}

// Three closed children with a newer listing cost one batched authority read and no full
// defect reads. Only the child with a person's request needs an event log read and a
// targeted lookup for the close decision of its next change.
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
	if got, unrelated := reads.carriedRequests.Load(), reads.unrelatedCarriedRequests.Load(); got != 1 || unrelated != 0 {
		t.Fatalf("the listing looked up %d carried requests (%d for other issues), want one for %s", got, unrelated, writeChild)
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

// The HTTP history route excludes a person's status change at the record's applied sequence.
// The boot therefore sees only the newer title edit, not authority to replace the committed done
// with the already observed testing. This exercises the consumer state, not the server by itself.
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
	w.dispatch = dispatch.New(board.url, nil)

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile the HTTP listing and event history: %v", err)
	}

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" || got.LastDispatchSeq != 3 {
		t.Fatalf("the listing's title edit reused an already applied person's status change: got %+v; want committed done with Dispatch's testing at 3", got)
	}
}

// serverErrorLine is the ERROR line of a listing that leaves an issue out of admission because
// Dispatch answered the read of its event log with a 5xx (listedWriteLeftOut).
const serverErrorLine = "workflow: the listing leaves out of admission an issue whose Dispatch event log read Dispatch answered with a server error"

// retryDispatch is the board's Dispatch (eventLogDispatch) whose every read of an event log fails
// with fail while it is set, and that runs onRead, where it is set, inside each such read before
// it answers. The test sets both before the reads that meet them start.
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

// retried runs the refresher (refreshRepositories) over w until the retry after the boot, its
// eighth job (retryListedWritesOnce), owes no issue a read. The refresher's first job prepares
// acme/widgets, on which both Apps are installed. The retry runs 10 ms doubling to 40 ms, and each
// wait the refresher asks for goes through its clock (recheckAfter): the first must be the retry's
// first 10 ms, since the boot left an issue owed and nothing else of the board is due, so the pass
// runs on the refresher's clock and backoff. The refresher has stopped when it returns, as the
// daemon's stop waits for it to.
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
		<-done
	}()
	testwait.Eventually(t, "the retry after the boot owing no read", func() bool { return !w.owesListedWrites() })
	mu.Lock()
	defer mu.Unlock()
	if len(waits) == 0 || waits[0] != initial {
		t.Fatalf("the refresher asked its clock for %v, want the retry's first %s first", waits, initial)
	}
}

// rootLogEvent is an event of writeRoot's Dispatch event log at seq, labelled for Legion, as
// EventsAfter serves it: the daemon's own todo where writeID is set, carrying it (the marked
// write's event), and a person's comment otherwise.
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

// The boot's listing leaves out of admission a recorded issue whose event log read Dispatch
// answered with a 5xx, and the retry after the boot reads it again (retryListedWritesOnce):
//
//   - a 5xx on the child's log alone: the boot ends, admission records writeTodo, and the child
//     stands as it stood, its identity open, with one ERROR line naming it, the answer's status and
//     its code, until its retry. Once Dispatch answers, the retry reads the log again and takes the
//     listed todo as the boot's listing would have: as the marked write's, with no move and the
//     identity matched at the write's sequence;
//   - a 5xx on every read of the events route, as Dispatch answers each one while its database
//     fails, which clears after the boot, with no event of the child delivered and the change's
//     todo row finished: the retry applies the person's todo the listing alone shows, down main's
//     path, where the running-child guard keeps the child's running change (workflow's ReenterChild
//     and keepNextChange): the child stays on its change 2 at generation 2 in planning, the record
//     takes Dispatch's todo at 4, one row writes in_progress back over it, and the identity stays
//     open. A request never starts a new run, and a newer todo after the
//     boot re-asserts the running change's status with its generation and its change unchanged.
//     With no retry, the todo is lost;
//   - the marked todo at 20 applies while the retry reads the root's log. The listing at 30
//     still names that write, so it must not start another run or change the identity's match.
//     The root stays in verifying and the todo is the status Dispatch shows.
//   - a 5xx on the log of the child holding a close committed, with no identity, whose listing
//     shows the testing the daemon wrote before the close: the boot leaves the child out, its
//     record closed as it stood, though the record is out of the workflow, and the retry reads the
//     log again and takes the listed testing as the daemon's own, keeping the close.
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

		if got := readIssue(t, w.pool, writeRoot); got.Phase != phase.Verifying || got.Status != "todo" || got.DispatchStatus != "todo" ||
			got.LastDispatchSeq != 30 {
			t.Fatalf("%s after the retry = %+v, want it in verifying with the shown todo recorded at 30", writeRoot, got)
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

// liveChildStatusEvent builds one issue.updated event of writeChild's Dispatch event log that also
// decodes as a live event (intake.DecodeDispatchEvent), carrying parent, rank and resolved_repo.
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
	if by == "daemon" && changed == "status" {
		payload["status_rights"] = true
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

// A retry listing prepared from an older record snapshot must not replay a person's status change
// that already applied while the retry read Dispatch's event log: a title edit at sequence 5
// carries no new status change and must keep a close committed at sequence 4.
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
		w.dispatch = dispatch.New(board.url, nil)

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile across page boundary: %v", err)
		}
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
		w.dispatch = dispatch.New(board.url, nil)

		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile person round trip across page boundary: %v", err)
		}
		got := readIssue(t, w.pool, writeChild)
		if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 204 {
			t.Fatalf("page-2 person round trip did not apply testing: got %+v", got)
		}
	})
}

// The unrecorded todo issues the tests below add to writeBoard's listing: architectTodo, a child
// of writeRoot, and grandchildTodo, a child of architectTodo; strayTodo, a child of strayParent,
// an unlabelled backlog issue the workflow does not record, at the top of its chain.
const architectTodo, grandchildTodo, strayParent, strayTodo = "CAPTURE-890", "CAPTURE-891", "CAPTURE-892", "CAPTURE-893"

// childTodoSummary is the listing's summary of key, an unrecorded todo under parent at sequence 2,
// labelled for Legion where handed is set.
func childTodoSummary(key, parent, rank string, handed bool) dispatch.IssueSummary {
	return dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "todo", Rank: rank, Parent: &parent, HandedOver: handed, LastSeq: 2}
}

// childTodoLog is key's Dispatch event log as EventsAfter serves it: session's move of key to todo
// at sequence 2, which Dispatch marked as authorized (status_rights) where authorized is set.
func childTodoLog(key, session string, authorized bool) []json.RawMessage {
	payload := map[string]any{"key": key, "status": "todo", "title": key, "changed": []string{"status"}}
	if authorized {
		payload["status_rights"] = true
	}
	raw, err := json.Marshal(map[string]any{"id": 2, "issue_key": key, "seq": 2, "type": "issue.updated", "notify": true,
		"actor": map[string]string{"kind": "session", "id": session}, "payload": payload})
	if err != nil {
		panic(err)
	}
	return []json.RawMessage{raw}
}

// The boot listing reads the Dispatch event log of an unrecorded todo child only where the child's
// parent chain, as the listing shows it, reaches an issue the workflow records or one labelled for
// Legion, or the child carries the label itself (prefetchListedChildTodoHistories): a pass of
// admission records such a child only under a recorded parent, under a parent the same pass
// records first (admit's parentsFirst), or as a root of its own. It takes from that log who set the
// todo (childTodoHistory.take, intake.NewestStatusChange), and admission records only a todo
// Dispatch authorized, at todo for admission's first start. Each case runs the whole boot reconcile
// over writeBoard with writeChild closed:
//
//   - the managing architect's marked todo under writeRoot: recorded in writeRoot's tree;
//   - a session's unmarked todo under writeRoot: read, and recorded nowhere;
//   - a grandchild's todo under a todo child the same pass records: read, and recorded in
//     writeRoot's tree with its parent where marked, nowhere where not;
//   - a todo under an unlabelled backlog issue nothing records: no read, and no record, whoever
//     set it;
//   - a labelled todo under that issue: read, and recorded as a root of its own.
func TestTheBootListingReadsWhoSetAnUnrecordedChildsTodoOnlyOnAChainLegionHolds(t *testing.T) {
	t.Parallel()
	marked := func(key string) []json.RawMessage { return childTodoLog(key, "ses_architect", true) }
	unmarked := func(key string) []json.RawMessage { return childTodoLog(key, "ses_worker", false) }
	stray := dispatch.IssueSummary{Key: strayParent, ResolvedRepo: "acme/widgets", Title: strayParent, Status: "backlog", Rank: "D", LastSeq: 1}
	for _, tc := range []struct {
		name   string
		listed []dispatch.IssueSummary
		logs   map[string][]json.RawMessage
		// reads is the number of reads of each listed key's event log, and trees the tree each
		// listed key is recorded in, "" for none.
		reads map[string]int
		trees map[string]string
	}{
		{name: "the managing architect's marked todo under the recorded parent",
			listed: []dispatch.IssueSummary{childTodoSummary(architectTodo, writeRoot, "A1", false)},
			logs:   map[string][]json.RawMessage{architectTodo: marked(architectTodo)},
			reads:  map[string]int{architectTodo: 1}, trees: map[string]string{architectTodo: writeRoot}},
		{name: "a session's unmarked todo under the recorded parent",
			listed: []dispatch.IssueSummary{childTodoSummary(architectTodo, writeRoot, "A1", false)},
			logs:   map[string][]json.RawMessage{architectTodo: unmarked(architectTodo)},
			reads:  map[string]int{architectTodo: 1}, trees: map[string]string{architectTodo: ""}},
		{name: "a grandchild's unmarked todo under a child the same pass records",
			listed: []dispatch.IssueSummary{childTodoSummary(grandchildTodo, architectTodo, "A2", false), childTodoSummary(architectTodo, writeRoot, "A1", false)},
			logs:   map[string][]json.RawMessage{architectTodo: marked(architectTodo), grandchildTodo: unmarked(grandchildTodo)},
			reads:  map[string]int{architectTodo: 1, grandchildTodo: 1}, trees: map[string]string{architectTodo: writeRoot, grandchildTodo: ""}},
		{name: "a grandchild's marked todo under a child the same pass records",
			listed: []dispatch.IssueSummary{childTodoSummary(grandchildTodo, architectTodo, "A2", false), childTodoSummary(architectTodo, writeRoot, "A1", false)},
			logs:   map[string][]json.RawMessage{architectTodo: marked(architectTodo), grandchildTodo: marked(grandchildTodo)},
			reads:  map[string]int{architectTodo: 1, grandchildTodo: 1}, trees: map[string]string{architectTodo: writeRoot, grandchildTodo: writeRoot}},
		{name: "a marked todo under an unlabelled issue nothing records",
			listed: []dispatch.IssueSummary{stray, childTodoSummary(strayTodo, strayParent, "D1", false)},
			logs:   map[string][]json.RawMessage{strayTodo: marked(strayTodo)},
			reads:  map[string]int{strayParent: 0, strayTodo: 0}, trees: map[string]string{strayParent: "", strayTodo: ""}},
		{name: "an unmarked todo under an unlabelled issue nothing records",
			listed: []dispatch.IssueSummary{stray, childTodoSummary(strayTodo, strayParent, "D1", false)},
			logs:   map[string][]json.RawMessage{strayTodo: unmarked(strayTodo)},
			reads:  map[string]int{strayParent: 0, strayTodo: 0}, trees: map[string]string{strayParent: "", strayTodo: ""}},
		{name: "a labelled marked todo under an unlabelled issue nothing records",
			listed: []dispatch.IssueSummary{stray, childTodoSummary(strayTodo, strayParent, "D1", true)},
			logs:   map[string][]json.RawMessage{strayTodo: marked(strayTodo)},
			reads:  map[string]int{strayParent: 0, strayTodo: 1}, trees: map[string]string{strayParent: "", strayTodo: strayTodo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, logs := writeBoard(t, noIdentity, "", record.DoneStatus, 1, nil, nil)
			putOutboxIssue(t, w.pool, w.records, closedWriteChild())
			client.listed = append(client.listed, tc.listed...)
			for key, log := range tc.logs {
				client.logs[key] = log
			}

			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			for key, want := range tc.reads {
				if got := client.logReads[key]; got != want {
					t.Errorf("the event log of %s was read %d times, want %d", key, got, want)
				}
			}
			for key, tree := range tc.trees {
				got := readIssue(t, w.pool, key)
				switch {
				case tree == "" && got != nil:
					t.Errorf("%s after the listing = %+v, want no record", key, got)
				case tree != "" && (got == nil || got.Tree != tree || got.Status != "todo"):
					t.Errorf("%s after the listing = %+v, want it recorded at todo in the tree of %s", key, got, tree)
				}
			}
			if lines := loggedMessages(t, logs.String(), leftOutLine); len(lines) != 0 {
				t.Errorf("the listing logged %v, want no issue left out", lines)
			}
		})
	}
}

// A listing leaves out of admission an unrecorded todo child under writeRoot whose event log read
// Dispatch answered with a 5xx, with one ERROR line naming it, and applies the rest of the
// listing; the retry after the boot reads the log again, and admission records the child the
// managing architect's marked todo moved (retryListedWritesOnce): the boot's listing, and a
// repository recovery's, which owes the child to that retry too.
func TestTheRetryAfterTheBootTakesAnUnrecordedChildTodoAListingLeftOutOnAServerError(t *testing.T) {
	t.Parallel()
	board := func(t *testing.T) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
		t.Helper()
		w, client, logs := writeBoard(t, noIdentity, "", record.DoneStatus, 1, nil, nil)
		putOutboxIssue(t, w.pool, w.records, closedWriteChild())
		client.listed = append(client.listed, childTodoSummary(architectTodo, writeRoot, "A1", false))
		client.logs[architectTodo] = childTodoLog(architectTodo, "ses_architect", true)
		client.logErrs[architectTodo] = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "database unavailable"}
		return w, client, logs
	}
	leftOut := func(t *testing.T, w *workflowRuntime, logs *syncBuffer) {
		t.Helper()
		if got := readIssue(t, w.pool, writeTodo); got == nil {
			t.Fatalf("%s has no record after the listing left %s out, want the listing to go on and record it", writeTodo, architectTodo)
		}
		if got := readIssue(t, w.pool, architectTodo); got != nil {
			t.Fatalf("%s after the listing = %+v, want no record while its log is unread", architectTodo, got)
		}
		if lines := loggedMessages(t, logs.String(), serverErrorLine); len(lines) != 1 || lines[0]["level"] != "ERROR" ||
			lines[0]["issue"] != architectTodo || lines[0]["status"] != float64(http.StatusServiceUnavailable) {
			t.Fatalf("the lines leaving an issue out on a 5xx = %v, want one ERROR line naming %s and 503:\n%s", lines, architectTodo, logs.String())
		}
		if !w.owesListedWrites() {
			t.Fatalf("the retry after the boot owes no read after the listing left %s out", architectTodo)
		}
	}
	recorded := func(t *testing.T, w *workflowRuntime, client *eventLogDispatch) {
		t.Helper()
		client.logErrs[architectTodo] = nil

		retried(t, w)

		if got := readIssue(t, w.pool, architectTodo); got == nil || got.Tree != writeRoot {
			t.Fatalf("%s after the retry = %+v, want it recorded in the tree of %s", architectTodo, got, writeRoot)
		}
		if got := client.logReads[architectTodo]; got != 2 {
			t.Fatalf("the event log of %s was read %d times, want twice: the listing's and the retry's", architectTodo, got)
		}
	}

	t.Run("the boot's listing", func(t *testing.T) {
		w, client, logs := board(t)
		if err := w.reconcile(t.Context()); err != nil {
			t.Fatalf("reconcile with a 5xx on %s's log = %v, want the boot to end", architectTodo, err)
		}
		leftOut(t, w, logs)
		recorded(t, w, client)
	})

	t.Run("a repository recovery's listing", func(t *testing.T) {
		w, client, logs := board(t)
		w.recovering = map[string]bool{"acme/widgets": true}
		w.recoverRepositories(t.Context())
		if warnings := loggedMessages(t, logs.String(), notRecovered); len(warnings) != 0 {
			t.Fatalf("the recovery warned %v, want its listing applied with %s left out", warnings, architectTodo)
		}
		leftOut(t, w, logs)
		recorded(t, w, client)
	})
}
