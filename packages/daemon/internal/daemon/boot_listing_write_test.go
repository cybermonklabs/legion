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

	"github.com/jackc/pgx/v5"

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

func writeEvent(seq int64, by, status string) json.RawMessage {
	return childEvent(seq, by, status, "status")
}

func editEvent(seq int64, by, status string) json.RawMessage {
	return childEvent(seq, by, status, "title")
}

func childEvent(seq int64, by, status, changed string) json.RawMessage {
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

func writeBoard(t *testing.T, status string, seq int64, log []json.RawMessage, readErr error) (*workflowRuntime, *eventLogDispatch, *syncBuffer) {
	t.Helper()
	return writeBoardOn(t, record.NewStore(), status, seq, log, readErr)
}

func writeBoardOn(t *testing.T, records record.Store, status string, seq int64, log []json.RawMessage,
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
	putOutboxIssue(t, pool, records, child)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: writeRoot, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "CAPTURE", writeRoot)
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

func closedWriteChild() record.Issue {
	parent := writeRoot
	return record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent, Phase: phase.Done,
		Generation: 2, Status: record.DoneStatus, DispatchStatus: "retro", Rank: "B", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

func TestABootListingThatCannotReadAChildsEventLogLeavesItOutOrFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		log     []json.RawMessage
		readErr error
		leftOut *unreadableLog
		fails   string
	}{
		{name: "a page the client cannot read",
			readErr: &dispatch.EventLogError{Event: 2, Seq: 3, Err: errors.New("page issue events for " + writeChild + ": non-ascending sequence 3 after 3")},
			leftOut: &unreadableLog{event: 2, seq: 3, cause: "non-ascending sequence 3 after 3"}},
		{name: "a log that does not decode",
			log: []json.RawMessage{writeEvent(2, "daemon", "todo"), json.RawMessage(fmt.Sprintf(
				`{"id":3,"issue_key":%q,"seq":3,"type":"issue.updated","actor":{"kind":"user","id":"a-person"},"notify":true,"payload":"todo"}`, writeChild))},
			leftOut: &unreadableLog{event: 2, seq: 3, cause: "decode Dispatch event 2 of 2"}},
		{name: "a refused read fails the listing",
			readErr: &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_QUERY", Message: "invalid query"}, fails: "invalid query"},
		{name: "a read with no answer fails the listing",
			readErr: &dispatch.TransientError{Err: errors.New("dial tcp 127.0.0.1:1: connect: connection refused")}, fails: "connection refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, logs := writeBoard(t, "todo", 3, tc.log, tc.readErr)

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
			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			if len(client.logReads) > 1 || client.logReads[writeRoot] != 0 || client.logReads[writeTodo] != 0 {
				t.Fatalf("the boot read the event logs %v, want %s's alone", client.logReads, writeChild)
			}
			got := readIssue(t, w.pool, writeChild)
			if got == nil {
				t.Fatalf("%s has no record after the listing", writeChild)
			}
			if got.Generation != 2 || got.NextChange != 2 || got.Phase != phase.Planning || got.Status != "in_progress" || got.DispatchStatus != "testing" ||
				got.LastDispatchSeq != 1 {
				t.Fatalf("%s after the listing = generation %d, change %d, %s with %s, Dispatch's %s at %d; want it as it stood: no move and no sequence advance",
					writeChild, got.Generation, got.NextChange, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq)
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
			log: []json.RawMessage{writeEvent(2, "daemon", "testing")}, reads: 1, child: kept(2, "testing")},
		{name: "a person's in_progress after the daemon's testing is the newest", status: "in_progress", seq: 3,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing"), writeEvent(3, "person", "in_progress")}, reads: 1, child: applied(3, "in_progress")},
		{name: "a person's in_progress after the listing", status: "testing", seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing"), writeEvent(3, "person", "in_progress")}, reads: 1, child: kept(2, "testing")},
		{name: "the daemon's testing after a person's listed in_progress", status: "in_progress", seq: 2,
			log: []json.RawMessage{writeEvent(2, "person", "in_progress"), writeEvent(3, "daemon", "testing")}, reads: 1, child: applied(2, "in_progress")},
		{name: "the daemon's testing after a listed comment", status: "testing", seq: 2,
			log: []json.RawMessage{commentEvent(2), writeEvent(3, "daemon", "testing")}, reads: 1, child: applied(2, "testing")},
		{name: "a person's comment and title edit after the daemon's testing", status: "testing", seq: 4,
			log: []json.RawMessage{writeEvent(2, "daemon", "testing"), commentEvent(3), editEvent(4, "person", "testing")}, reads: 1, child: kept(4, "testing")},
		{name: "the daemon's title edit after a person's testing", status: "testing", seq: 3,
			log: []json.RawMessage{writeEvent(2, "person", "testing"), editEvent(3, "daemon", "testing")}, reads: 1, child: applied(3, "testing")},
		{name: "a person's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "person", "in_progress"), writeEvent(4, "person", "testing")}, reads: 1, child: applied(4, "testing")},
		{name: "a daemon edit after a person's round trip", status: "testing", seq: 5, observed: "testing", after: 2,
			log:   []json.RawMessage{writeEvent(3, "person", "in_progress"), writeEvent(4, "person", "testing"), editEvent(5, "daemon", "testing")},
			reads: 1, child: applied(5, "testing")},
		{name: "a person's title edit at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{editEvent(3, "person", "testing")}, reads: 1, child: kept(3, "testing")},
		{name: "a person's same-status write at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{childEvent(3, "person", "testing", "")}, reads: 1, child: kept(3, "testing")},
		{name: "a person's comment at the already observed testing", status: "testing", seq: 3, observed: "testing", after: 2,
			log: []json.RawMessage{commentEvent(3)}, reads: 1, child: kept(3, "testing")},
		{name: "a person's round trip beyond a listed edit", status: "testing", seq: 3, observed: "testing", after: 2,
			log:   []json.RawMessage{editEvent(3, "person", "testing"), writeEvent(4, "person", "in_progress"), writeEvent(5, "person", "testing")},
			reads: 1, child: kept(3, "testing")},
		{name: "another session's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "session", "in_progress"), writeEvent(4, "session", "testing")}, reads: 1, child: kept(4, "testing")},
		{name: "the daemon's round trip to the already observed testing", status: "testing", seq: 4, observed: "testing", after: 2,
			log: []json.RawMessage{writeEvent(3, "daemon", "in_progress"), writeEvent(4, "daemon", "testing")}, reads: 1, child: kept(4, "testing")},
		{name: "a listing of done: no read", status: record.DoneStatus, seq: 2,
			log: []json.RawMessage{writeEvent(2, "daemon", record.DoneStatus)}, reads: 0, child: kept(2, record.DoneStatus)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, logs := writeBoard(t, tc.status, tc.seq, tc.log, nil)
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
	}{
		{name: "a person's todo", by: "person", person: "a-person"},
		{name: "a session's todo", by: "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, _ := writeBoard(t, "todo", 2, []json.RawMessage{writeEvent(2, tc.by, "todo")}, nil)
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
			w, client, _ := writeBoard(t, "backlog", 2, []json.RawMessage{writeEvent(2, tc.by, "backlog")}, nil)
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
			w, client, _ := writeBoard(t, "todo", 2, []json.RawMessage{writeEvent(2, "person", "todo")}, nil)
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
				client.logs[writeChild] = []json.RawMessage{writeEvent(seq, "person", "icebox")}
				if err := w.reconcile(context.Background()); err != nil {
					t.Fatalf("reconcile the listing's icebox: %v", err)
				}
				listings, seq = 3, seq+1
			}
			client.listed[1].Status, client.listed[1].LastSeq = record.DoneStatus, seq
			client.logs[writeChild] = []json.RawMessage{writeEvent(seq, tc.by, record.DoneStatus)}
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
	w, client, _ := writeBoardOn(t, reads, record.DoneStatus, 2, []json.RawMessage{commentEvent(2)}, nil)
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
	w, _, _ := writeBoard(t, "testing", 3, nil, nil)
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

func TestTheRetryAfterTheBootTakesAnIssueTheListingLeftOutOnAServerError(t *testing.T) {
	t.Parallel()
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
		w, client, logs := writeBoard(t, "todo", 3, []json.RawMessage{writeEvent(2, "daemon", "todo"), commentEvent(3)},
			&dispatch.Error{Status: http.StatusServiceUnavailable, Code: "DATABASE_UNAVAILABLE", Message: "database unavailable"})
		if err := w.reconcile(context.Background()); err != nil {
			t.Fatalf("reconcile with a 5xx on the child's log = %v, want the boot to end", err)
		}
		if got := readIssue(t, w.pool, writeTodo); got == nil {
			t.Fatalf("%s has no record after the listing left %s out, want the listing to go on and record it", writeTodo, writeChild)
		}
		untouched(t, w, writeChild, phase.Planning, "in_progress")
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
		if got := client.logReads[writeChild]; got != 2 {
			t.Fatalf("the event log of %s was read %d times, want twice: the boot's and the retry's", writeChild, got)
		}
	})

	t.Run("a 5xx on every log read that clears after the boot", func(t *testing.T) {
		w, client, _ := writeBoard(t, "todo", 4,
			[]json.RawMessage{writeEvent(2, "daemon", "todo"), writeEvent(3, "daemon", "in_progress"), writeEvent(4, "person", "todo")}, nil)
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
	})

	t.Run("a 5xx on a closed child's log", func(t *testing.T) {
		w, client, logs := writeBoard(t, "testing", 2, []json.RawMessage{writeEvent(2, "daemon", "testing")},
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
	w, client, _ := writeBoard(t, "testing", 5, []json.RawMessage{away, back, edit}, nil)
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
		w, _, _ := writeBoard(t, "testing", 203, nil, nil)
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
		got := readIssue(t, w.pool, writeChild)
		if got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus || got.DispatchStatus != "testing" || got.LastDispatchSeq != 203 {
			t.Fatalf("page-2 daemon testing replaced committed done: got %+v", got)
		}
	})

	t.Run("person round trip across page boundary applies testing", func(t *testing.T) {
		w, _, _ := writeBoard(t, "testing", 204, nil, nil)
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
		got := readIssue(t, w.pool, writeChild)
		if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 204 {
			t.Fatalf("page-2 person round trip did not apply testing: got %+v", got)
		}
	})
}

func committedFoldEvent() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":3,"issue_key":%q,"seq":3,"type":"issue.closed","notify":true,`+
		`"actor":{"kind":"session","id":"former-parent-architect","proven":true},`+
		`"payload":{"key":%q,"status":"done","title":%q,"parent":%q,"rank":"B","resolved_repo":"acme/widgets",`+
		`"close":{"disposition":"cancelled","folded_into":%q,"reason":"The parent carries the remaining work.",`+
		`"actor":{"kind":"session","id":"former-parent-architect","proven":true},"request_id":null}}}`,
		writeChild, writeChild, writeChild, writeRoot, writeRoot))
}

func TestBootProjectsARecordedFoldWithoutAnotherCloseReceipt(t *testing.T) {
	t.Parallel()
	fold := committedFoldEvent()
	withheld := json.RawMessage(strings.Replace(string(fold),
		fmt.Sprintf(`"folded_into":%q,"reason":"The parent carries the remaining work.",`, writeRoot), "", 1))
	if string(withheld) == string(fold) {
		t.Fatal("the restricted reader's event still has the receiving issue and reason")
	}
	for _, fixture := range []struct {
		name   string
		status string
		event  json.RawMessage
	}{
		{"recorded in progress", "in_progress", fold},
		{"done status already observed", record.DoneStatus, fold},
		{"receiving issue hidden from the daemon", record.DoneStatus, withheld},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			events := []json.RawMessage{commentEvent(2), fixture.event, editEvent(4, "person", record.DoneStatus)}
			w, client, _ := writeBoard(t, record.DoneStatus, 4, events, nil)
			check, task, defect := seedChildAwaitingFold(t, w, fixture.status)
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("reconcile folded close: %v", err)
			}
			if client.logReads[writeChild] != 1 {
				t.Fatalf("listing read %d child event logs, want one", client.logReads[writeChild])
			}
			requireFoldedChild(t, w, 4, check, task, defect)
		})
	}
}

func TestNativeBootProjectsARecordedFoldWithoutAnotherCloseReceipt(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{commentEvent(2), committedFoldEvent(), editEvent(4, "person", record.DoneStatus)}
	w, client, _ := writeBoard(t, record.DoneStatus, 4, events, nil)
	w.taskIssues = &taskIssueQueue{work: w}
	other := closedWriteChild()
	other.Key, other.Title = writeTodo, writeTodo
	other.Status, other.DispatchStatus = "in_progress", "in_progress"
	putOutboxIssue(t, w.pool, w.records, other)
	client.logErrs[writeTodo] = &dispatch.EventLogError{Event: 1, Seq: 2, Err: errors.New("malformed status event")}
	const settledKey = "CAPTURE-873"
	settled := closedWriteChild()
	settled.Key, settled.Title, settled.DispatchStatus = settledKey, settledKey, record.DoneStatus
	putOutboxIssue(t, w.pool, w.records, settled)
	client.listed = append(client.listed, dispatch.IssueSummary{
		Key: settledKey, Title: settledKey, ResolvedRepo: settled.Repo, Status: record.DoneStatus,
		Rank: "D", Parent: settled.Parent, LastSeq: 2,
	})
	const refoldedKey = "CAPTURE-874"
	refolded := settled
	refolded.Key, refolded.Title = refoldedKey, refoldedKey
	putOutboxIssue(t, w.pool, w.records, refolded)
	client.listed = append(client.listed, dispatch.IssueSummary{
		Key: refoldedKey, Title: refoldedKey, ResolvedRepo: refolded.Repo, Status: record.DoneStatus,
		Rank: "E", Parent: refolded.Parent, LastSeq: 4,
	})
	// Dispatch reopened this child at sequence 2 and folded it at 3 while the daemon was down.
	client.foldCloseSeq = map[string]int64{refoldedKey: 3}
	for _, event := range []json.RawMessage{writeEvent(2, "person", "testing"), committedFoldEvent(), editEvent(4, "person", record.DoneStatus)} {
		client.logs[refoldedKey] = append(client.logs[refoldedKey], json.RawMessage(strings.ReplaceAll(string(event), writeChild, refoldedKey)))
	}
	client.issues = make(map[string]dispatch.Issue, len(client.listed))
	for i, summary := range client.listed {
		if summary.Key == writeTodo {
			summary.Status, summary.Parent, summary.LastSeq = record.DoneStatus, other.Parent, 2
			client.listed[i] = summary
		}
		client.issues[summary.Key] = summary.Issue()
	}
	check, task, defect := seedChildAwaitingFold(t, w, record.DoneStatus)
	for range 2 {
		if err := w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("native admission after the committed fold: %v", err)
		}
	}
	if client.logReads[writeChild] != 1 {
		t.Fatalf("two native boot reconciliations read %d child event logs, want exactly one", client.logReads[writeChild])
	}
	requireFoldedChild(t, w, 4, check, task, defect)
	if got := client.logReads[settledKey]; got != 0 {
		t.Fatalf("native admission read the settled child's event log %d times, want none", got)
	}
	foldedAgain := readIssue(t, w.pool, refoldedKey)
	if foldedAgain == nil || foldedAgain.LastDispatchSeq != 4 {
		t.Fatalf("native admission missed the newer fold after reopening: %+v", foldedAgain)
	}
	var saved record.StoredWait
	if err := json.Unmarshal(foldedAgain.CloseWait, &saved); err != nil || saved.ClosedAtSeq != 3 {
		t.Fatalf("reopened child's committed fold sequence = %d, want 3: %v", saved.ClosedAtSeq, err)
	}
	if got := client.logReads[refoldedKey]; got != 0 {
		t.Fatalf("the newer fold used %d history reads, want the close receipt", got)
	}
	kept := readIssue(t, w.pool, writeTodo)
	if kept == nil || kept.Status != other.Status || w.taskIssues.retryReads[writeTodo] != 2 || w.owesIssueReconcile() {
		t.Fatalf("the unreadable close should owe only a timed retry without projecting status: issue %+v, timed retries %v, immediate retry %t",
			kept, w.taskIssues.retryReads, w.owesIssueReconcile())
	}
}

func TestLiveProjectsARecordedFoldAfterTheActorLeaves(t *testing.T) {
	t.Parallel()
	w, _, _ := writeBoard(t, record.DoneStatus, 4, nil, nil)
	check, task, defect := seedChildAwaitingFold(t, w, record.DoneStatus)
	for i, raw := range []json.RawMessage{
		committedFoldEvent(), liveChildStatusEvent(4, "person", record.DoneStatus, "title"), committedFoldEvent(),
	} {
		fact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, raw)
		if err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if _, err := intake.ApplyFact(t.Context(), w.pool, "dispatch", fmt.Sprintf("fold-%d", i), fact, w.handlers...); err != nil {
			t.Fatalf("apply event: %v", err)
		}
	}
	requireFoldedChild(t, w, 4, check, task, defect)
}

func TestALaterEditProjectsTheFoldBeforeItsNotificationArrives(t *testing.T) {
	t.Parallel()
	edit := liveChildStatusEvent(4, "person", record.DoneStatus, "external_links")
	events := []json.RawMessage{commentEvent(2), committedFoldEvent(), edit}
	w, client, _ := writeBoard(t, record.DoneStatus, 4, events, nil)
	check, task, defect := seedChildAwaitingFold(t, w, "in_progress")
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, writeChild,
			[]record.PullRequestLink{{Issue: writeChild, Repo: "acme/widgets", Number: 41}}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: writeChild, Repo: "acme/widgets", Number: 41, Branch: "off-task-branch", HeadSHA: "head-41",
			State: record.PullRequestOpen,
		})
	})
	for i, raw := range []json.RawMessage{edit, committedFoldEvent()} {
		fact, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, raw)
		if err != nil {
			t.Fatalf("decode event: %v", err)
		}
		prepared, err := w.prepareRepository(t.Context(), fact.(intake.DispatchIssue))
		if err != nil {
			t.Fatalf("prepare event: %v", err)
		}
		if _, err := intake.ApplyFact(t.Context(), w.pool, "dispatch", fmt.Sprintf("reordered-fold-%d", i), prepared, w.handlers...); err != nil {
			t.Fatalf("apply event: %v", err)
		}
	}
	if client.logReads[writeChild] != 1 {
		t.Fatalf("a later edit triggered %d child event reads, want one", client.logReads[writeChild])
	}
	requireFoldedChild(t, w, 4, check, task, defect)
	if err := store.Transact(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		links, err := w.records.PullRequestLinksOf(ctx, tx, writeChild)
		if err == nil && len(links) != 0 {
			return fmt.Errorf("the fold lost the later edit removing the child's links: %+v", links)
		}
		if err != nil {
			return err
		}
		pr, err := w.records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 41)
		if err == nil && pr != nil {
			return fmt.Errorf("the unlinked off-task pull request is still attributed to %s", pr.Issue)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedChildAwaitingFold(t *testing.T, w *workflowRuntime, status string) (record.WaitCheck, record.PlanTask, int64) {
	t.Helper()
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Phase != phase.Planning || child.NextChange == 0 {
		t.Fatalf("expected a running child before the fold: %+v", child)
	}
	check := record.WaitCheck{ID: "remaining-check", When: "after_merge", Answer: "no", Reason: "no_result"}
	wait, err := json.Marshal(record.StoredWait{Entered: catchUpClock(), Checks: []record.WaitCheck{check}})
	if err != nil {
		t.Fatal(err)
	}
	child.CloseWait, child.Status = wait, status
	if status == record.DoneStatus {
		child.DispatchStatus = status
	}
	putOutboxIssue(t, w.pool, w.records, *child)
	var task record.PlanTask
	var defect int64
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		plan, err := records.Plan(ctx, tx, child.Key, child.Generation)
		if err != nil {
			return err
		}
		if plan == nil || len(plan.Tasks) != 1 || plan.Tasks[0].State != record.TaskRunning {
			return fmt.Errorf("want one running child task, got %+v", plan)
		}
		task = plan.Tasks[0]
		defect, err = records.PutDefect(ctx, tx, record.Defect{
			Issue: child.Key, Generation: child.Generation, Kind: record.DefectKindCheck,
			Check: check.ID, Result: "failed-result", Text: "A previous result failed this check.", ReportedAt: catchUpClock(),
		})
		return err
	})
	return check, task, defect
}

func requireFoldedChild(t *testing.T, w *workflowRuntime, seq int64, check record.WaitCheck, before record.PlanTask, defect int64) {
	t.Helper()
	ctx := t.Context()
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.DispatchStatus != record.DoneStatus ||
		child.LastDispatchSeq != seq || child.NextChange != 0 || child.ClosedOnChecksAt != nil {
		t.Fatalf("projected child = %+v, want done at %d without a check-based close or open change", child, seq)
	}
	var saved record.StoredWait
	if err := json.Unmarshal(child.CloseWait, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Closed == nil || saved.ClosedAtSeq != 3 || len(saved.Checks) != 1 || saved.Checks[0] != check {
		t.Fatalf("the folded child's final wait is %+v, want ended at the close sequence 3 with the unfinished check intact", saved)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		plan, err := w.records.Plan(ctx, tx, child.Key, child.Generation)
		if err != nil {
			return err
		}
		if plan == nil {
			return fmt.Errorf("the folded child lost its plan")
		}
		task, ok := plan.TaskOf(before.Task)
		if !ok || task.State != record.TaskLeft || task.Place != before.Place || task.Branch != before.Branch {
			return fmt.Errorf("folded task = %+v, want %s left at %+v with branch %q", task, before.Task, before.Place, before.Branch)
		}
		defects, err := w.records.OpenDefects(ctx, tx, child.Key)
		if err != nil {
			return err
		}
		if len(defects) != 1 || defects[0].ID != defect {
			return fmt.Errorf("open defects = %+v, want original defect %d", defects, defect)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	parent := readIssue(t, w.pool, writeRoot)
	var holdsSlot bool
	if err := w.pool.QueryRow(ctx, `select exists (select from slots where issue = $1)`, writeRoot).Scan(&holdsSlot); err != nil {
		t.Fatal(err)
	}
	if parent == nil || parent.Phase != phase.Implementing || parent.Status != "in_progress" || !holdsSlot {
		t.Fatalf("parent = %+v, holds slot = %t, want the existing implementing run and slot", parent, holdsSlot)
	}
	var statusWrites, receipts, launches int
	if err := w.pool.QueryRow(ctx, `select
		count(*) filter (where kind = $2),
		count(*) filter (where (kind = $3 and payload->>'body' like '%before the checks of its goal closed it%')
			or (kind = $4 and payload->>'kind' = 'child-closed')),
		count(*) filter (where kind in ($5, $6) or (kind = $7 and payload->>'op' = 'start'))
		from outbox where issue = $1`, writeChild, string(record.OutboxKindDispatchStatus),
		string(record.OutboxKindDispatchMessage), string(record.OutboxKindNotice), string(record.OutboxKindCheckLook),
		string(record.OutboxKindRetroBound), string(record.OutboxKindSupervise)).Scan(&statusWrites, &receipts, &launches); err != nil {
		t.Fatal(err)
	}
	if statusWrites != 0 || receipts != 0 || launches != 0 {
		t.Fatalf("fold queued %d status writes, %d ordinary close receipts and %d follow-up launches, want zero of each", statusWrites, receipts, launches)
	}
}
