package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The board of the boot listing's preparation of a recorded issue's write (listedWrite): the root
// writeRoot works in implementing, and its child writeChild stands in planning on its next change
// 2, which admission promoted, the record at Dispatch sequence 1 with testing shown. The store
// keeps the identity of the change's own todo write, read at that sequence, as each case says.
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
)

// writeEvent is one issue.updated event of the child's Dispatch event log, as EventsAfter serves it,
// at seq: by the daemon's own session where by is "daemon" and by a person otherwise, moving the
// child to status, and carrying writeID where it is set (the marked write's own event).
func writeEvent(seq int64, by, status, writeID string) json.RawMessage {
	actor := map[string]string{"kind": "user", "id": "a-person"}
	if by == "daemon" {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(writeChild)}
	}
	payload := map[string]any{"key": writeChild, "status": status, "title": writeChild, "changed": []string{"status"}}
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
	pool := isolatedOutboxPool(t)
	consumers := bootClaimConsumers(t, pool)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	records := record.NewStore()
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
		_, err := tx.Exec(ctx, `insert into status_write_ids (write_id, issue, outbox_row, read_seq, matched_seq) values ($1, $2, 900001, 1, $3)`,
			writeID, writeChild, matched)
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
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger)
	admission := admit.New(records, engine, 2, "CAPTURE", logger)
	return &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "write-boot",
		log: logger, consumers: consumers,
	}, client, logs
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

// The boot listing's preparation gives a recorded issue's listed fact the write id of the newest
// status change of the issue's Dispatch event log after the record's sequence and at or below the
// listing's (listedWrite), so admission and the engine take a listed todo that is a next change's
// own todo write as they take that write's event: with no move, and the identity matched at the
// listing's sequence (workflow's ownNextChangeWrite). It reads the log once, and only for an issue
// that holds an open identity (record.Store.OpenStatusWrites). Each case runs the whole boot
// reconcile, with a fake Dispatch:
//
//   - the marked write is the newest status change (a comment after it): the identity is matched and
//     the child stays at its generation in planning;
//   - a person's todo after the write and the promotion's in_progress is the newest: no write id, so
//     main's path, which re-enters the child at generation 3, and the identity stays open;
//   - the log moved past the listing: a person's backlog, or the promotion's in_progress, came after
//     the listing's sequence, so the write is still the newest the listing shows, and it is matched;
//     read past the listing, the later change named no write and the listed todo re-entered the
//     child (TestABootListingBeforeAPersonsLaterMoveTakesTheMarkedWrite in internal/admit drives the
//     prepared fact through admission and the person's move after it);
//   - no identity, and an identity already matched: the log is not read, and the listing takes
//     main's path, a re-entry and an edit;
//   - a page the client cannot read (an *dispatch.EventLogError) and a log the daemon cannot decode:
//     the child is left out of admission's decision, its record and its identity as they stand, with
//     one ERROR line naming it, the event's place in the log and its sequence, and the listing goes
//     on, recording writeTodo; fallen through to main's path, the listed todo re-entered the child;
//   - a refused read fails the listing, naming the child, and records nothing.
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
	}{
		{name: "the marked write is the newest status change", identity: openIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), commentEvent(3)}, reads: 1, matched: 3, child: kept(3)},
		{name: "a person's later todo is the newest status change", identity: openIdentity, status: "todo", seq: 4,
			log:   []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", ""), writeEvent(4, "person", "todo", "")},
			reads: 1, matched: 0, child: reentered},
		{name: "a person's backlog after the listing", identity: openIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "person", "backlog", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "the promotion's in_progress after the listing", identity: openIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), writeEvent(3, "daemon", "in_progress", "")}, reads: 1, matched: 2, child: kept(2)},
		{name: "no identity: no read", identity: noIdentity, status: "todo", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write)}, reads: 0, matched: -1, child: reentered},
		{name: "a matched identity: no read", identity: matchedIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{commentEvent(3)}, reads: 0, matched: 2, child: kept(3)},
		{name: "a page the client cannot read", identity: openIdentity, status: "todo", seq: 3,
			readErr: &dispatch.EventLogError{Event: 2, Seq: 3, Err: errors.New("page issue events for " + writeChild + ": non-ascending sequence 3 after 3")},
			reads:   1, matched: 0, child: untouched, leftOut: &unreadableLog{event: 2, seq: 3, cause: "non-ascending sequence 3 after 3"}},
		{name: "a log that does not decode", identity: openIdentity, status: "todo", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "todo", write), json.RawMessage(fmt.Sprintf(
				`{"id":3,"issue_key":%q,"seq":3,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":"todo"}`, writeChild))},
			reads: 1, matched: 0, child: untouched, leftOut: &unreadableLog{event: 2, seq: 3, cause: "decode Dispatch event 2 of 2 of " + writeChild}},
		{name: "a refused read fails the listing", identity: openIdentity, status: "todo", seq: 3,
			readErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "database unavailable"},
			reads:   1, matched: 0, child: untouched, fails: "database unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, logs := writeBoard(t, tc.identity, write, tc.status, tc.seq, tc.log, tc.readErr)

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
