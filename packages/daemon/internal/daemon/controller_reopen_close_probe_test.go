package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type probeLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *probeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *probeLog) matching(words ...string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []string
	for line := range strings.Lines(l.buf.String()) {
		for _, word := range words {
			if strings.Contains(line, word) {
				found = append(found, strings.TrimSpace(line))
				break
			}
		}
	}
	return found
}

type probeApply struct {
	status     string
	revision   int64
	generation uint64
	readmitted int64
	verified   bool
	rows       int
}

func withProbeDelivery(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	delivered := deliveredSnapshot(snapshot.Issue, nil)
	snapshot.Plan, snapshot.Tasks, snapshot.Attempts = delivered.Plan, delivered.Tasks, delivered.Attempts
	snapshot.PullRequests, snapshot.Checks = delivered.PullRequests, delivered.Checks
	return snapshot
}

// TestProbeAControllerReopenedRootCloseBeforeAdmission asks whether the daemon can ask Dispatch to
// close a root the controller moved to todo after its verified close, before the record admits that
// todo. The issue worker applies each snapshot through the delivered close (closeDelivered, the first
// close step of applyTaskSnapshot) with the root's delivered work in the snapshot, as Dispatch keeps it
// after a reopen. The outbox then runs the queued close with the automatic close check. Each case
// fails where a close request for the reopened root reached Dispatch; the control with no reopen fails
// where none did.
func TestProbeAControllerReopenedRootCloseBeforeAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reopen, via, first string
		outboxFirst, second      bool
	}{
		{name: "control: no reopen, a reload hint", first: "reload", outboxFirst: true},
		{name: "control: the controller's todo hint first", reopen: "controller", first: "todo", outboxFirst: true},
		{name: "a comment hint read after the controller's todo", reopen: "controller", first: "comment", outboxFirst: true},
		{name: "a comment hint, the todo hint, then the outbox", reopen: "controller", first: "comment"},
		{name: "a late close hint read after the controller's todo", reopen: "controller", first: "close", outboxFirst: true},
		{name: "a consumer gap read after the controller's todo", reopen: "controller", first: "gap", outboxFirst: true},
		{name: "a consumer gap read, then a comment hint, after the controller's todo", reopen: "controller", first: "gap then comment", outboxFirst: true},
		{name: "a give-up read, then a comment hint, after the controller's todo", reopen: "controller", first: "give-up then comment", outboxFirst: true},
		{name: "a reload hint with no revision read after the controller's todo", reopen: "controller", first: "unnumbered reload", outboxFirst: true},
		{name: "a comment hint read after a person's todo", reopen: "person", first: "comment", outboxFirst: true},
		{name: "second reopen: control, the controller's todo hint first", reopen: "controller", first: "todo", outboxFirst: true, second: true},
		{name: "second reopen: a comment hint read after the controller's todo", reopen: "controller", first: "comment", outboxFirst: true, second: true},
		{name: "second reopen: a late close hint read after the controller's todo", reopen: "controller", first: "close", outboxFirst: true, second: true},
		{name: "control: the controller's todo hint after its backlog", reopen: "controller", via: "controller", first: "todo", outboxFirst: true},
		{name: "a comment hint read after the controller's backlog and todo", reopen: "controller", via: "controller", first: "comment", outboxFirst: true},
		{name: "a late backlog hint read after the controller's backlog and todo", reopen: "controller", via: "controller", first: "park", outboxFirst: true},
		{name: "a comment hint read after a person's backlog and the controller's todo", reopen: "controller", via: "person", first: "comment", outboxFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			board, client, w, before := newScratchCloseRoot(t, false)
			logs := &probeLog{}
			w.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			project, issue := before.Project, before.Issue
			holdSlot(t, w.pool, issue)
			openTree(t, w.pool, project, issue)
			var appliedMu sync.Mutex
			var applied []probeApply
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				local := recordOf(t, w.pool, w.records, issue)
				err := w.closeDelivered(ctx, withProbeDelivery(snapshot))
				appliedMu.Lock()
				defer appliedMu.Unlock()
				applied = append(applied, probeApply{status: snapshot.Status, revision: snapshot.Revision, generation: local.Generation,
					readmitted: local.ReadmittedSeq, verified: local.VerifiedClosedRoot(), rows: statusRowsOf(t, w.pool, issue)})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			w.taskIssues = queue
			w.admission = admit.New(w.records, w.engine, 1, project, w.log)
			queue.lifecycleHandlers = admit.Handlers(w.records, project, w.engine, w.admission)
			closes := scratchCloses(t, board.base)
			runner := &outbox{dispatchProject: project, pool: w.pool, records: w.records, dispatch: client, requestClose: closes.request,
				closeState: client.ReadCloseState, checkAutomaticClose: w.readAutomaticCloseWait, now: time.Now, log: w.log,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			runner.wakeFoldTasks = func(string) {}
			eventAt := func(seq int64) scratchEvent {
				t.Helper()
				for _, event := range scratchEventsOf(t, board.base, issue) {
					if event.Seq == seq {
						return event
					}
				}
				t.Fatalf("Dispatch has no event of %s at revision %d", issue, seq)
				return scratchEvent{}
			}
			reconcile := func(what string, hint intake.IssueHint) {
				t.Helper()
				err := queue.reconcile(ctx, hint)
				local := recordOf(t, w.pool, w.records, issue)
				t.Logf("PROBE %s: hint %s event %d revision %d lifecycle %t reload %t: error %v; record generation %d readmitted %d status %s verified %t seen %d; status rows %d",
					what, hint.Kind, hint.Event, hint.Revision, hint.Lifecycle, hint.Reload, err,
					local.Generation, local.ReadmittedSeq, local.Status, local.VerifiedClosedRoot(), local.LastDispatchSeq, statusRowsOf(t, w.pool, issue))
			}
			sendCloses := func(when string) {
				t.Helper()
				queued := statusRowsOf(t, w.pool, issue)
				drained, _ := runner.drain(ctx, issue, []record.OutboxKind{record.OutboxKindDispatchStatus})
				t.Logf("PROBE outbox %s: %d status rows queued, drained %t, %d left; Dispatch close answers %q; Dispatch shows %s",
					when, queued, drained, statusRowsOf(t, w.pool, issue), closes.answers, dispatchStatusOf(t, board.base, board.token, issue))
			}
			var todo scratchEvent
			todoHint := func() intake.IssueHint {
				return intake.IssueHint{Issue: issue, Event: todo.ID, Revision: todo.Seq, Kind: todo.Type, Lifecycle: true}
			}
			if tc.reopen == "" {
				reconcile("reload at the open root", intake.IssueHint{Issue: issue, Revision: before.Revision, Reload: true})
				sendCloses("after the reload")
			} else {
				db, err := pgx.Connect(ctx, board.database)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close(context.Background()) })
				current := func() int64 {
					t.Helper()
					row, err := client.IssueRow(ctx, issue)
					if err != nil {
						t.Fatal(err)
					}
					return row.LastSeq
				}
				moveAs := func(actor, status string) scratchEvent {
					t.Helper()
					switch actor {
					case "person":
						return eventAt(movedByPerson(t, board.base, issue, status).LastSeq)
					case "daemon":
						stored, err := client.IssueRow(ctx, issue)
						if err != nil {
							t.Fatal(err)
						}
						written, err := client.SetStatusAt(ctx, stored, status)
						if err != nil {
							t.Fatalf("move %s to %s as the daemon: %v", issue, status, err)
						}
						return eventAt(written.LastSeq)
					}
					setDispatchStatus(t, board.base, issue, status)
					seq := current()
					if tag, err := db.Exec(ctx, `update events
						set actor = '{"kind":"session","id":"controller"}', payload = payload || '{"status_role":"controller"}'
						where issue_key = $1 and seq = $2 and type = 'issue.updated'`, issue, seq); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("attribute the %s at revision %d to the controller: %v, %v", status, seq, tag, err)
					}
					return eventAt(seq)
				}
				deliver := func(what string, event scratchEvent, lifecycle bool) {
					t.Helper()
					reconcile(what, intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: lifecycle})
				}
				closeNow := func() scratchEvent {
					t.Helper()
					closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: current()})
					if err != nil || closed.Outcome != closedOutcome {
						t.Fatalf("Dispatch close = %+v, %v", closed, err)
					}
					return eventAt(closed.Revision)
				}
				if tc.second {
					deliver("the first verified close", closeNow(), true)
					deliver("the controller's first todo", moveAs("controller", "todo"), true)
					deliver("the daemon's in_progress", moveAs("daemon", "in_progress"), true)
				}
				closeEvent := closeNow()
				if tc.first != "close" {
					deliver("the verified close", closeEvent, true)
					if took := recordOf(t, w.pool, w.records, issue); !took.VerifiedClosedRoot() {
						t.Logf("PROBE the record did not take the verified close at revision %d as verified: %+v", closeEvent.Seq, took)
					}
				}
				var park scratchEvent
				if tc.via != "" {
					park = moveAs(tc.via, "backlog")
					if tc.first != "park" {
						deliver("the backlog", park, true)
					}
				}
				var comment scratchEvent
				if strings.HasSuffix(tc.first, "comment") {
					dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
						map[string]string{"body": "A note posted on the closed root."}, nil)
					comment = eventAt(current())
				}
				todo = moveAs(tc.reopen, "todo")
				shown, err := client.WorkflowSnapshot(ctx, issue)
				if err != nil || shown.Status != "todo" || !shown.Open {
					t.Fatalf("Dispatch after the todo = %+v, %v", shown, err)
				}
				lifecycle, _ := json.Marshal(shown.Lifecycle)
				people, _ := json.Marshal(shown.People)
				t.Logf("PROBE Dispatch: close at %d (event %d), todo at %d (event %d, actor %+v); workflow revision %d lifecycle %s people %s",
					closeEvent.Seq, closeEvent.ID, todo.Seq, todo.ID, todo.Actor, shown.Revision, lifecycle, people)
				switch tc.first {
				case "todo":
					reconcile("the todo first", todoHint())
				case "comment":
					deliver("the comment before the todo", comment, false)
				case "close":
					deliver("the late close before the todo", closeEvent, false)
				case "park":
					deliver("the late backlog before the todo", park, true)
				case "unnumbered reload":
					reconcile("a reload with no revision before the todo", intake.IssueHint{Issue: issue, Reload: true})
				case "gap", "gap then comment", "give-up then comment":
					cause, keys := issueReconcileOnGap, []string(nil)
					if strings.HasPrefix(tc.first, "give-up") {
						cause, keys = issueReconcileOnGiveUp, []string{issue}
					}
					left := w.reconcileIssues(ctx, cause, keys)
					local := recordOf(t, w.pool, w.records, issue)
					t.Logf("PROBE %s read: owed %+v; record generation %d readmitted %d status %s verified %t seen %d; status rows %d",
						cause, left, local.Generation, local.ReadmittedSeq, local.Status, local.VerifiedClosedRoot(), local.LastDispatchSeq, statusRowsOf(t, w.pool, issue))
					if strings.HasSuffix(tc.first, "comment") {
						deliver("the comment after the read, before the todo", comment, false)
					}
				}
				if tc.outboxFirst {
					sendCloses("before the todo hint")
				}
				if tc.first != "todo" {
					reconcile("the todo", todoHint())
				}
				sendCloses("at the end")
			}
			appliedMu.Lock()
			seenApplies := applied
			appliedMu.Unlock()
			for i, seen := range seenApplies {
				t.Logf("PROBE apply %d: snapshot %s at %d; record generation %d readmitted %d verified %t; status rows after the delivered close %d",
					i, seen.status, seen.revision, seen.generation, seen.readmitted, seen.verified, seen.rows)
			}
			for _, line := range logs.matching("close", "reopened root", "readmi", "admi") {
				t.Logf("PROBE log: %s", line)
			}
			state, err := client.ReadCloseState(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			request, _ := json.Marshal(state.Request)
			t.Logf("PROBE Dispatch close state: %s %s newest request %s", state.State, state.Disposition, request)
			if tc.reopen == "" {
				if len(closes.answers) == 0 {
					t.Errorf("CONTROL: the delivered open root asked Dispatch no close; the instrument sees nothing")
				}
				return
			}
			if len(closes.answers) != 0 {
				t.Errorf("REACHED: the daemon asked Dispatch to close the reopened root before its architect's turn: answers %q, Dispatch shows %s",
					closes.answers, dispatchStatusOf(t, board.base, board.token, issue))
			}
		})
	}
}
