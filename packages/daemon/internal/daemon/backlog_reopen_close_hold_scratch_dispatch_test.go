package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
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

const (
	clearedRootCloseWaitsLog   = "issue worker: Dispatch shows the verified close of the root cleared and the daemon has not readmitted it; its automatic close waits"
	reopenedRootCloseWaitsLog  = "issue worker: reopened root waits for its architect before automatic close"
	rootReopenRigAnotherSender = `{"kind":"session","id":"an-architect-session"}`
	rootReopenRigController    = `{"kind":"session","id":"controller"}`
)

type rootReopenLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *rootReopenLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *rootReopenLog) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var messages []string
	for line := range strings.Lines(l.buf.String()) {
		var entry struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil {
			messages = append(messages, entry.Msg)
		}
	}
	return messages
}

func (l *rootReopenLog) count(message string) int {
	n := 0
	for _, seen := range l.messages() {
		if seen == message {
			n++
		}
	}
	return n
}

// rootReopenPlan names the moves of a verified-closed root before the rig sends its queued closes.
// second closes the root once before, and lets the controller's todo readmit it. park names who
// moves the closed root to backlog, if anyone, and todo who then moves it to todo. first names the
// hint the issue worker reads before the outbox runs: "todo", "comment" (a comment posted before the
// todo) or "park" (the backlog hint, read only after the todo).
type rootReopenPlan struct {
	second bool
	park   string
	todo   string
	first  string
}

// rootReopenRig runs one delivered root of a scratch Dispatch through the issue worker and the
// outbox. The worker's apply asks the delivered close (closeDelivered, the close step of
// applyTaskSnapshot) with the root's delivered work in the snapshot, as Dispatch keeps it after a
// reopen. The outbox checks the automatic close before it sends a queued close, as in production.
type rootReopenRig struct {
	t      *testing.T
	ctx    context.Context
	board  *scratchDispatch
	client *dispatch.HTTPClient
	w      *workflowRuntime
	queue  *taskIssueQueue
	runner *outbox
	closes *closeAsks
	logs   *rootReopenLog
	db     *pgx.Conn
	issue  string
	before dispatch.WorkflowSnapshot
}

func newRootReopenRig(t *testing.T) *rootReopenRig {
	t.Helper()
	ctx := t.Context()
	board, client, w, before := newScratchCloseRoot(t, false)
	logs := &rootReopenLog{}
	w.log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	project, issue := before.Project, before.Issue
	holdSlot(t, w.pool, issue)
	openTree(t, w.pool, project, issue)
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return w.closeDelivered(ctx, withRootDelivery(snapshot))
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
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return &rootReopenRig{t: t, ctx: ctx, board: board, client: client, w: w, queue: queue, runner: runner,
		closes: closes, logs: logs, db: db, issue: issue, before: before}
}

func withRootDelivery(snapshot dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	delivered := deliveredSnapshot(snapshot.Issue, nil)
	snapshot.Plan, snapshot.Tasks, snapshot.Attempts = delivered.Plan, delivered.Tasks, delivered.Attempts
	snapshot.PullRequests, snapshot.Checks = delivered.PullRequests, delivered.Checks
	return snapshot
}

func (r *rootReopenRig) eventAt(seq int64) scratchEvent {
	r.t.Helper()
	for _, event := range scratchEventsOf(r.t, r.board.base, r.issue) {
		if event.Seq == seq {
			return event
		}
	}
	r.t.Fatalf("Dispatch has no event of %s at revision %d", r.issue, seq)
	return scratchEvent{}
}

func (r *rootReopenRig) revision() int64 {
	r.t.Helper()
	row, err := r.client.IssueRow(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.LastSeq
}

func (r *rootReopenRig) closeVerified() scratchEvent {
	r.t.Helper()
	closed, err := r.client.RequestClose(r.ctx, r.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: r.revision()})
	if err != nil || closed.Outcome != closedOutcome {
		r.t.Fatalf("Dispatch close of %s = %+v, %v", r.issue, closed, err)
	}
	return r.eventAt(closed.Revision)
}

func (r *rootReopenRig) move(actor, status string) scratchEvent {
	r.t.Helper()
	switch actor {
	case "person":
		return r.eventAt(movedByPerson(r.t, r.board.base, r.issue, status).LastSeq)
	case "daemon":
		stored, err := r.client.IssueRow(r.ctx, r.issue)
		if err != nil {
			r.t.Fatal(err)
		}
		written, err := r.client.SetStatusAt(r.ctx, stored, status)
		if err != nil {
			r.t.Fatalf("move %s to %s as the daemon: %v", r.issue, status, err)
		}
		return r.eventAt(written.LastSeq)
	}
	sender, role := rootReopenRigController, `{"status_role":"controller"}`
	if actor == "session" {
		sender, role = rootReopenRigAnotherSender, `{}`
	}
	setDispatchStatus(r.t, r.board.base, r.issue, status)
	seq := r.revision()
	tag, err := r.db.Exec(r.ctx, `update events set actor = $3::jsonb, payload = payload || $4::jsonb
		where issue_key = $1 and seq = $2 and type = 'issue.updated'`, r.issue, seq, sender, role)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("attribute the %s of %s at revision %d to %s: %v, %v", status, r.issue, seq, actor, tag, err)
	}
	return r.eventAt(seq)
}

func (r *rootReopenRig) comment() scratchEvent {
	r.t.Helper()
	dispatchCall(r.t, r.board.base, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments",
		map[string]string{"body": "A note posted on the closed root."}, nil)
	return r.eventAt(r.revision())
}

func (r *rootReopenRig) reconcile(hint intake.IssueHint) {
	r.t.Helper()
	if err := r.queue.reconcile(r.ctx, hint); err != nil {
		r.t.Fatalf("the issue worker's read of %s at revision %d (%s): %v; %s", r.issue, hint.Revision, hint.Kind, err, r.state())
	}
}

func (r *rootReopenRig) deliver(event scratchEvent, lifecycle bool) {
	r.t.Helper()
	r.reconcile(intake.IssueHint{Issue: r.issue, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: lifecycle})
}

func (r *rootReopenRig) sendCloses() {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, r.issue, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		r.t.Errorf("the outbox run of %s left its due status rows: %s", r.issue, r.state())
	}
}

func (r *rootReopenRig) record() record.Issue {
	r.t.Helper()
	return recordOf(r.t, r.w.pool, r.w.records, r.issue)
}

func (r *rootReopenRig) reopen(plan rootReopenPlan) scratchEvent {
	r.t.Helper()
	if plan.second {
		r.deliver(r.closeVerified(), true)
		r.deliver(r.move("controller", "todo"), true)
		r.deliver(r.move("daemon", "in_progress"), true)
	}
	r.deliver(r.closeVerified(), true)
	if took := r.record(); !took.VerifiedClosedRoot() {
		r.t.Fatalf("the record did not take the verified close of %s: %+v", r.issue, took)
	}
	var parked scratchEvent
	if plan.park != "" {
		parked = r.move(plan.park, "backlog")
		if plan.first != "park" {
			r.deliver(parked, true)
		}
	}
	var note scratchEvent
	if plan.first == "comment" {
		note = r.comment()
	}
	todo := r.move(plan.todo, "todo")
	hint := intake.IssueHint{Issue: r.issue, Event: todo.ID, Revision: todo.Seq, Kind: todo.Type, Lifecycle: true}
	switch plan.first {
	case "todo":
		r.reconcile(hint)
	case "comment":
		r.deliver(note, false)
	case "park":
		r.deliver(parked, true)
	default:
		r.t.Fatalf("unknown first hint %q", plan.first)
	}
	r.sendCloses()
	if plan.first != "todo" {
		r.reconcile(hint)
	}
	r.sendCloses()
	return todo
}

func (r *rootReopenRig) state() string {
	r.t.Helper()
	local := r.record()
	shown, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
	var readmission []byte
	if err == nil && shown.Lifecycle != nil {
		readmission, _ = json.Marshal(shown.Lifecycle.Readmission)
	}
	return fmt.Sprintf("Dispatch shows %s (read error %v) with readmission %s; close answers %q; record generation %d readmitted %d status %s verified %t seen %d; status rows %d; log %q",
		dispatchStatusOf(r.t, r.board.base, r.board.token, r.issue), err, readmission, r.closes.answers,
		local.Generation, local.ReadmittedSeq, local.Status, local.VerifiedClosedRoot(), local.LastDispatchSeq,
		statusRowsOf(r.t, r.w.pool, r.issue), r.logs.messages())
}

func (r *rootReopenRig) requireOpenAtTodo() {
	r.t.Helper()
	if len(r.closes.answers) != 0 || dispatchStatusOf(r.t, r.board.base, r.board.token, r.issue) != "todo" || statusRowsOf(r.t, r.w.pool, r.issue) != 0 {
		r.t.Errorf("the daemon asked Dispatch to close the reopened root %s, or queued that close: %s", r.issue, r.state())
	}
}

// TestAReopenThroughBacklogHoldsTheAutomaticCloseOfAVerifiedClosedRoot covers a verified-closed root
// that the controller or a person moves to backlog, after which the controller moves it to todo.
// Dispatch shows the backlog as an authorized clear of the close, but it does not count the
// controller's later todo as a readmission of the root, so the record keeps the verified close. The
// automatic close of the delivered root then waits: no close request reaches Dispatch and the root
// stays open at todo, whichever hint the issue worker reads first.
func TestAReopenThroughBacklogHoldsTheAutomaticCloseOfAVerifiedClosedRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan rootReopenPlan
	}{
		{name: "the controller's todo hint after its backlog", plan: rootReopenPlan{park: "controller", todo: "controller", first: "todo"}},
		{name: "a comment hint read after the controller's backlog and todo", plan: rootReopenPlan{park: "controller", todo: "controller", first: "comment"}},
		{name: "a late backlog hint read after the controller's backlog and todo", plan: rootReopenPlan{park: "controller", todo: "controller", first: "park"}},
		{name: "a comment hint read after a person's backlog and the controller's todo", plan: rootReopenPlan{park: "person", todo: "controller", first: "comment"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRootReopenRig(t)
			r.reopen(tc.plan)
			r.requireOpenAtTodo()
			if local := r.record(); local.Generation != 1 || local.ReadmittedSeq != 0 || !local.VerifiedClosedRoot() {
				t.Errorf("the controller's todo after the backlog readmitted %s: %s", r.issue, r.state())
			}
			if r.logs.count(clearedRootCloseWaitsLog) == 0 {
				t.Errorf("the daemon did not log that the close of %s waits after Dispatch cleared it: %s", r.issue, r.state())
			}
		})
	}
}

// TestAnUnclearedVerifiedCloseOfARootStillGetsItsAutomaticClose shows that the hold for a cleared
// close is not a blanket hold. A delivered root that was never closed gets its automatic close. So
// does a verified-closed root that a session other than the controller, or the daemon itself, moves
// to todo: Dispatch shows no authorized clear of that close. A second verified close, newer than the
// clear and the readmission of the first, gets its automatic close after such a todo too.
func TestAnUnclearedVerifiedCloseOfARootStillGetsItsAutomaticClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan *rootReopenPlan
	}{
		{name: "no close, a reload hint"},
		{name: "another session's todo", plan: &rootReopenPlan{todo: "session", first: "todo"}},
		{name: "the daemon's todo", plan: &rootReopenPlan{todo: "daemon", first: "todo"}},
		{name: "another session's todo after a second verified close", plan: &rootReopenPlan{second: true, todo: "session", first: "todo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRootReopenRig(t)
			if tc.plan == nil {
				r.reconcile(intake.IssueHint{Issue: r.issue, Revision: r.before.Revision, Reload: true})
				r.sendCloses()
			} else {
				r.reopen(*tc.plan)
			}
			if !slices.Equal(r.closes.answers, []string{closedOutcome}) || dispatchStatusOf(t, r.board.base, r.board.token, r.issue) != "done" {
				t.Errorf("the delivered root %s did not get its automatic close: %s", r.issue, r.state())
			}
			if r.logs.count(clearedRootCloseWaitsLog) != 0 {
				t.Errorf("the close of %s waited for a clear that Dispatch does not show: %s", r.issue, r.state())
			}
		})
	}
}

// TestATodoThatReadmitsAVerifiedClosedRootHoldsItsCloseForTheArchitect covers the todos that
// Dispatch counts as a readmission of a verified-closed root: a person's todo after the person's
// backlog, and the controller's todo straight after the close, for a first or a second close. The
// issue worker admits the todo before it applies the reopened snapshot, whichever hint it reads
// first, so the record holds the new generation, and the automatic close waits for the architect's
// turn, not for the cleared close.
func TestATodoThatReadmitsAVerifiedClosedRootHoldsItsCloseForTheArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		plan       rootReopenPlan
		generation uint64
	}{
		{name: "a person's todo hint after the person's backlog", plan: rootReopenPlan{park: "person", todo: "person", first: "todo"}, generation: 2},
		{name: "a comment hint read after the person's backlog and todo", plan: rootReopenPlan{park: "person", todo: "person", first: "comment"}, generation: 2},
		{name: "the controller's todo hint", plan: rootReopenPlan{todo: "controller", first: "todo"}, generation: 2},
		{name: "a comment hint read after the controller's todo", plan: rootReopenPlan{todo: "controller", first: "comment"}, generation: 2},
		{name: "a comment hint read after the controller's todo on a second close", plan: rootReopenPlan{second: true, todo: "controller", first: "comment"}, generation: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRootReopenRig(t)
			todo := r.reopen(tc.plan)
			r.requireOpenAtTodo()
			if local := r.record(); local.Generation != tc.generation || local.ReadmittedSeq != todo.Seq || local.VerifiedClosedRoot() {
				t.Errorf("the todo of %s at revision %d did not readmit it at generation %d: %s", r.issue, todo.Seq, tc.generation, r.state())
			}
			if r.logs.count(reopenedRootCloseWaitsLog) == 0 || r.logs.count(clearedRootCloseWaitsLog) != 0 {
				t.Errorf("the close of %s did not wait for the architect of the readmitted root alone: %s", r.issue, r.state())
			}
		})
	}
}
