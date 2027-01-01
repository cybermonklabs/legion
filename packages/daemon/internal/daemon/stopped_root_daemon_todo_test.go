package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestATodoOfABegunRootThatItsOwnStopHoldsMovesTheStopAndTheGenerationTogether: a person's backlog
// stops the running root, whose handout is recorded, so its todo asks for its history
// (TaskRootNeedsHistory). The root then moves back to todo, by the daemon's own write that a person
// asked for (an own-write asker that names the person, as the outbox records for a person's approval
// of the root's primary spec) or by the person's own move, and a person then retitles it. Where the
// stream drops the todo, the retitle's reload reads the todo from the root's own log
// (recoverMissedTaskStop). Whatever route the todo takes, the custody write and admission must agree:
// the daemon's todo that a person asked for clears the stop as the person's own todo does, so it reads
// the root's history first and re-admits the root once at a new generation. A cleared stop at the old
// generation leaves the root with no hold and no run. The daemon's todo that no person asked for leaves
// the stop and the generation. The late notifications change nothing.
func TestATodoOfABegunRootThatItsOwnStopHoldsMovesTheStopAndTheGenerationTogether(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(backlogStopRoot)}
	for _, tc := range []struct {
		name    string
		by      dispatch.Actor
		asked   bool
		dropped bool
		resumes bool
	}{
		{name: "control: the person's todo, its notification dropped", by: backlogStopPerson, dropped: true, resumes: true},
		{name: "control: the daemon's todo no person asked for, its notification dropped", by: daemon, dropped: true},
		{name: "the daemon's todo a person asked for, its notification delivered", by: daemon, asked: true, resumes: true},
		{name: "the daemon's todo a person asked for, its notification dropped", by: daemon, asked: true, dropped: true, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			if _, err := rig.w.pool.Exec(ctx, `update issues set handout_seq = 1 where key = $1`, backlogStopRoot); err != nil {
				t.Fatal(err)
			}
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped == nil || stopped.StoppedBy != backlogStopRoot || stopped.StopSeq == 0 || !stopped.TaskRootNeedsHistory(stopped.LastDispatchSeq+1) {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself at that event's sequence, with a todo that asks for its history",
					backlogStopRoot, stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", tc.by, backlogStopTo("todo"))
			if tc.asked {
				if _, err := rig.w.pool.Exec(ctx, `insert into own_write_askers (issue, reading_seq, status, requester, person, operation, landed_seq)
					values ($1, $2, 'todo', 'person', $3, 'legion:outbox:1', $4)`, backlogStopRoot, todo.Seq-1, backlogStopPerson.ID, todo.Seq); err != nil {
					t.Fatalf("record the person who asked for the daemon's todo of %s: %v", backlogStopRoot, err)
				}
			}
			later := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" })
			agree := func(when string) {
				t.Helper()
				got := readIssue(t, rig.w.pool, backlogStopRoot)
				want, by := stopped.Generation, backlogStopRoot
				if tc.resumes {
					want, by = stopped.Generation+1, ""
				}
				if got.Generation != want || got.StoppedBy != by || tc.resumes && got.ReadmittedSeq != todo.Seq {
					t.Fatalf("%s %s after its todo at %d and the retitle at %d: generation %d, re-admitted at %d, stopped by %q; "+
						"want generation %d, stopped by %q (re-admitted at the todo: %t)", backlogStopRoot, when, todo.Seq, later.Seq,
						got.Generation, got.ReadmittedSeq, got.StoppedBy, want, by, tc.resumes)
				}
			}
			for _, event := range []intake.DispatchIssue{todo, later} {
				if !tc.dropped || event.Seq == later.Seq {
					rig.receive(t, event)
				}
			}
			agree("stands")
			rig.receive(t, todo)
			rig.receive(t, later)
			agree("after the late notifications stands")
		})
	}
}

type approvalTodoSnapshot struct {
	backlogStopTasks
	lifecycle report.TaskLifecycle
}

func (r approvalTodoSnapshot) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := r.backlogStopTasks.WorkflowSnapshot(ctx, key)
	if key == backlogStopRoot {
		snapshot.Lifecycle = &r.lifecycle
	}
	return snapshot, err
}

type approvalTodoEvents struct {
	*backlogStopDispatch
	todoID               int64
	reads                atomic.Int32
	allowOwnWriteCatchUp bool
}

func (r *approvalTodoEvents) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if issue == backlogStopRoot && id == r.todoID {
		r.reads.Add(1)
	}
	return r.backlogStopDispatch.IssueEvent(ctx, issue, id)
}

func (*approvalTodoEvents) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("event pages are unavailable")
}

func (r *approvalTodoEvents) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	if r.allowOwnWriteCatchUp {
		return r.backlogStopDispatch.EventsAfter(ctx, issue, after)
	}
	return nil, errors.New("ranged event reads are unavailable")
}

func TestAWorkflowSnapshotRecoversTheDaemonsMissedApprovalTodo(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(backlogStopRoot)}
	for _, tc := range []struct {
		name                        string
		oldDispatch, asked, restart bool
		laterStatus                 string
	}{
		{name: "old Dispatch reads the person's approval", oldDispatch: true, asked: true},
		{name: "missed approval Todo", asked: true},
		{name: "missed approval Todo after a restart", asked: true, restart: true},
		{name: "later stop survives the missed approval Todo", asked: true, laterStatus: "backlog"},
		{name: "later status displaces the missed approval Todo", asked: true, laterStatus: "in_progress"},
		{name: "ordinary daemon Todo leaves the stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newBacklogStopRig(t, false)
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(rig.logs.String())
				}
			})
			stop := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			rig.receive(t, stop)
			if _, err := rig.w.pool.Exec(ctx, `update issues set handout_seq = 1 where key = $1`, backlogStopRoot); err != nil {
				t.Fatal(err)
			}
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped.StoppedBy != backlogStopRoot || stopped.StopSeq != stop.Seq || !stopped.TaskRootNeedsHistory(stop.Seq+1) {
				t.Fatalf("root does not hold its original stop: %+v", stopped)
			}
			todo := rig.client.move(t, backlogStopRoot, "status", daemon, backlogStopTo("todo"))
			if tc.asked {
				if _, err := rig.w.pool.Exec(ctx, `insert into own_write_askers (issue, reading_seq, status, requester, person, operation, landed_seq)
					values ($1, $2, 'todo', 'person', $3, 'legion:outbox:1', $4)`, backlogStopRoot, todo.Seq-1, backlogStopPerson.ID, todo.Seq); err != nil {
					t.Fatal(err)
				}
			}
			heldAt := stop.Seq
			if tc.laterStatus != "" {
				move := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(tc.laterStatus))
				if tc.laterStatus == "backlog" {
					heldAt = move.Seq
				}
			}
			park := func(seq int64) *report.TaskLifecycleEvent {
				return &report.TaskLifecycleEvent{ID: 1000 + seq, Seq: seq, Status: "backlog", Labeled: true,
					Cause: "backlog", By: backlogStopRoot, BySeq: seq,
					Actor: report.TaskLifecycleActor{Kind: backlogStopPerson.Kind, ID: backlogStopPerson.ID}}
			}
			events := &approvalTodoEvents{backlogStopDispatch: rig.client, todoID: 1000 + todo.Seq,
				allowOwnWriteCatchUp: tc.laterStatus != ""}
			queue := rig.w.taskIssues
			if !tc.oldDispatch {
				rig.w.dispatch = events
				lifecycle := report.TaskLifecycle{Last: park(heldAt), Holding: park(stop.Seq), HoldSeq: heldAt, Readmission: &report.TaskReadmission{}}
				if tc.laterStatus != "backlog" {
					lifecycle.UnattributedTodo = &report.TaskLifecycleEventRef{ID: events.todoID, Seq: todo.Seq}
				}
				queue.client = approvalTodoSnapshot{backlogStopTasks: backlogStopTasks{client: rig.client}, lifecycle: lifecycle}
			}
			if tc.restart {
				started, err := newTaskIssueQueue(rig.w, queue.client, queue.apply)
				if err != nil {
					t.Fatal(err)
				}
				started.life, started.retained, started.lifecycleHandlers = queue.life, queue.retained, queue.lifecycleHandlers
				rig.w.taskIssues = started
			}
			later := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) {
				summary.Title = "retitled after the missed Todo"
			})
			deliver := func(event intake.DispatchIssue, lifecycle bool) {
				t.Helper()
				hint := intake.IssueHint{Issue: event.Key, Event: 1000 + event.Seq, Revision: event.Seq, Kind: "issue.updated", Lifecycle: lifecycle}
				if err := rig.w.taskIssues.reconcile(ctx, hint); err != nil {
					t.Fatalf("reconcile notification at revision %d: %v", event.Seq, err)
				}
			}
			deliver(later, false)
			resumes := tc.asked && tc.laterStatus == ""
			check := func() {
				t.Helper()
				got := readIssue(t, rig.w.pool, backlogStopRoot)
				if resumes {
					if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
						t.Fatalf("approval Todo at %d left the root at generation %d, stopped by %q, admitted at %d", todo.Seq, got.Generation, got.StoppedBy, got.ReadmittedSeq)
					}
				} else if got.StoppedBy != backlogStopRoot || got.Generation != stopped.Generation || got.ReadmittedSeq != stopped.ReadmittedSeq {
					t.Fatalf("the root at generation %d is stopped by %q at sequence %d and readmitted at %d; want the original generation and the hold",
						got.Generation, got.StoppedBy, got.StopSeq, got.ReadmittedSeq)
				}
			}
			check()
			if !tc.oldDispatch {
				wantReads := int32(1)
				if tc.laterStatus != "" {
					wantReads = 0
				}
				if got := events.reads.Load(); got != wantReads {
					t.Fatalf("read the missed Todo %d times, want %d", got, wantReads)
				}
			}
			if resumes {
				deliver(todo, true)
				check()
			}
			rig.w.dispatch = rig.client
			rig.settle(t)
			check()
		})
	}
}

// TestTheDaemonsTodoOfARootAtItsVerifiedCloseLeavesTheStopAndWaits: Dispatch closes the root as
// verified at 1, and a person reopens it to backlog at 2, which holds the root by its own stop while
// Legion keeps the verified close. The daemon then writes todo at 3 for that person (an own-write
// asker that names the person, as after the person's approval of the root's primary spec). Only a
// person's own todo after the authorized reopen admits the root again (intake.ReadTaskReopenRecovery),
// so the daemon's todo must leave the stop and the generation, whether its notification arrives, or a
// person's retitle at 4 replays it, or a plain reload reads the root at todo. And the read must not
// fail: a history that only waits for that person's todo is no error to retry.
func TestTheDaemonsTodoOfARootAtItsVerifiedCloseLeavesTheStopAndWaits(t *testing.T) {
	t.Parallel()
	const root = "LEGION-396"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)}
	closedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	payload := func(status string, changed []string) map[string]any {
		return map[string]any{"key": root, "title": root, "status": status, "rank": "U", "labels": []string{dispatch.LegionLabel},
			"resolved_repo": "acme/widgets", "changed": changed}
	}
	closed := payload(record.DoneStatus, []string{"status"})
	closed["closed_at"], closed["close"] = closedAt, map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}
	log := []json.RawMessage{
		issueEvent(root, 1, "issue.closed", person, closed),
		issueEvent(root, 2, "issue.updated", person, payload("backlog", []string{"status", "closed_at"})),
		issueEvent(root, 3, "issue.updated", daemon, payload("todo", []string{"status"})),
		issueEvent(root, 4, "issue.updated", person, payload("todo", []string{"title"})),
	}
	for _, tc := range []struct {
		name     string
		hint     intake.IssueHint
		withFact bool
	}{
		{name: "the daemon's todo, its notification delivered", hint: intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3, Lifecycle: true}},
		{name: "the daemon's todo, its notification dropped, the retitle's delivered", hint: intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, Lifecycle: true}},
		{name: "a reload of the root at the daemon's todo", hint: intake.IssueHint{Issue: root, Revision: 3, Reload: true}},
		{name: "the daemon's todo, its notification delivered, with both snapshot facts", hint: intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1003, Revision: 3, Lifecycle: true}, withFact: true},
		{name: "the daemon's todo, its notification dropped, with both snapshot facts", hint: intake.IssueHint{Issue: root, Kind: "issue.updated", Event: 1004, Revision: 4, Lifecycle: true}, withFact: true},
		{name: "a reload of the root at the daemon's todo with both snapshot facts", hint: intake.IssueHint{Issue: root, Revision: 3, Reload: true}, withFact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: record.DoneStatus, Rank: "U", LastDispatchSeq: 2, HandedOver: true, ClosedOnChecksAt: &closedAt})
			if _, err := pool.Exec(ctx, `update issues set stopped_by = key, stop_seq = 2 where key = $1`, root); err != nil {
				t.Fatalf("hold %s by the stop of its reopen to backlog: %v", root, err)
			}
			if _, err := pool.Exec(ctx, `insert into own_write_askers (issue, reading_seq, status, requester, person, operation, landed_seq)
				values ($1, 2, 'todo', 'person', $2, 'legion:outbox:1', 3)`, root, person.ID); err != nil {
				t.Fatalf("record the person who asked for the daemon's todo of %s: %v", root, err)
			}
			held := readIssue(t, pool, root)
			if !held.VerifiedClosedRoot() || held.StoppedBy != root {
				t.Fatalf("premise: %s = %+v, want it at its verified close and held by its own stop", root, held)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Open: true, Labeled: true, Status: "todo", Revision: tc.hint.Revision}
			stored := map[int64]json.RawMessage{}
			for i, raw := range log[:tc.hint.Revision] {
				stored[1001+int64(i)] = raw
			}
			board := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{events: stored},
				log: map[string][]json.RawMessage{root: log[:tc.hint.Revision]}, snapshot: &snapshot}
			if tc.withFact {
				board.pageErr = errors.New("issue event ranges unavailable")
				park := &report.TaskLifecycleEvent{ID: 1002, Seq: 2, Status: "backlog", Labeled: true,
					Cause: "backlog", By: root, BySeq: 2, Actor: report.TaskLifecycleActor{Kind: person.Kind, ID: person.ID}}
				snapshot.Lifecycle = &report.TaskLifecycle{Last: park, Holding: park, HoldSeq: 2, CloseSeq: 1,
					UnattributedTodo: &report.TaskLifecycleEventRef{ID: 1003, Seq: 3},
					Readmission: &report.TaskReadmission{CloseWasRoot: true, RootStartFenceSeq: 3,
						Close: &report.TaskLifecycleEventRef{ID: 1001, Seq: 1}, CloseClear: &report.TaskLifecycleEventRef{ID: 1002, Seq: 2}},
				}
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}
			if err := queue.reconcile(ctx, tc.hint); err != nil {
				t.Fatalf("the worker's read of %s at %d, Dispatch showing todo: %v; want a read that waits for a person's todo", root, tc.hint.Revision, err)
			}
			if got := readIssue(t, pool, root); got.StoppedBy != root || got.Generation != held.Generation {
				t.Fatalf("%s after the daemon's todo at 3 stands at %s/%s, generation %d, stopped by %q; want it held by itself at generation %d",
					root, got.Phase, got.Status, got.Generation, got.StoppedBy, held.Generation)
			}
		})
	}
}

func TestSnapshotPersonTodoSupersedesAnApprovalTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		asked, refuseRanges bool
		refuseAdmission     bool
		fullCap, paused     bool
		linked              bool
	}{
		{name: "without an earlier asker", refuseRanges: true},
		{name: "ranged reads available", asked: true},
		{name: "ranged reads refused", asked: true, refuseRanges: true},
		{name: "a plain parent link", asked: true, refuseRanges: true, linked: true},
		{name: "a refused admission preserves the hold and receipts", asked: true, refuseRanges: true, refuseAdmission: true},
		{name: "the new generation waits at a full cap", asked: true, refuseRanges: true, fullCap: true},
		{name: "the new generation waits while paused", asked: true, refuseRanges: true, paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newBacklogStopRig(t, false)
			rig.w.handlers = admit.Handlers(rig.w.records, rig.w.dispatchProject, rig.w.engine, rig.w.admission)
			tasks := backlogStopTasks{client: rig.client, plainRoot: tc.linked}
			if tc.linked {
				parent := backlogStopWaiting
				rig.client.mu.Lock()
				rig.client.listed[0].Parent = &parent
				rig.client.mu.Unlock()
				if _, err := rig.w.pool.Exec(ctx, `update issues set parent = $2 where key = $1`, backlogStopRoot, parent); err != nil {
					t.Fatal(err)
				}
				rig.w.taskIssues.client = tasks
				rig.w.admission.UseTaskAdmission(tasks.WorkflowSnapshot, rig.w.wakeIssueReconcile)
			}
			stop := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			rig.receive(t, stop)
			if _, err := rig.w.pool.Exec(ctx, `update issues set handout_seq = 1 where key = $1`, backlogStopRoot); err != nil {
				t.Fatal(err)
			}
			stopped := readIssue(t, rig.w.pool, backlogStopRoot)
			if stopped.StoppedBy != backlogStopRoot || stopped.StopSeq != stop.Seq || !stopped.TaskRootNeedsHistory(stop.Seq+1) {
				t.Fatalf("premise: root does not hold the stop of a begun generation: %+v", stopped)
			}
			if tc.linked && (stopped.Tree != stopped.Key || intake.ParentKey(stopped.Parent) != backlogStopWaiting) {
				t.Fatalf("premise: the parked issue is a tree root linked under %s, got %+v", backlogStopWaiting, stopped)
			}
			if tc.fullCap || tc.paused {
				seedCatchUp(t, rig.w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					return records.ReleaseSlot(ctx, tx, backlogStopRoot)
				})
			}
			if tc.fullCap {
				holdSlot(t, rig.w.pool, backlogStopWaiting)
			}
			if tc.paused {
				if _, err := rig.w.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
					values ($1, now(), 'operator', 'test pause')`, rig.w.dispatchProject); err != nil {
					t.Fatal(err)
				}
			}
			checkSlots := func() {
				t.Helper()
				var held []string
				if err := rig.w.pool.QueryRow(ctx, `select coalesce(array_agg(issue order by issue), '{}') from slots`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if (tc.fullCap && (len(held) != 1 || held[0] != backlogStopWaiting)) || (tc.paused && len(held) != 0) {
					t.Fatalf("admission slots = %v with full cap %t and paused project %t", held, tc.fullCap, tc.paused)
				}
			}
			if tc.fullCap || tc.paused {
				checkSlots()
			}
			daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(backlogStopRoot)}
			approvalTodo := rig.client.move(t, backlogStopRoot, "status", daemon, backlogStopTo("todo"))
			if tc.asked {
				if _, err := rig.w.pool.Exec(ctx, `insert into own_write_askers (issue, reading_seq, status, requester, person, operation, landed_seq)
					values ($1, $2, 'todo', 'person', $3, 'legion:outbox:1', $4)`, backlogStopRoot, approvalTodo.Seq-1, backlogStopPerson.ID, approvalTodo.Seq); err != nil {
					t.Fatal(err)
				}
			}
			rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
			todo := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("todo"))
			title := rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(i *dispatch.IssueSummary) {
				i.Title = "retitled after the person's Todo"
			})
			actor := report.TaskLifecycleActor{Kind: backlogStopPerson.Kind, ID: backlogStopPerson.ID}
			lifecycle := report.TaskLifecycle{
				Last: &report.TaskLifecycleEvent{ID: 1000 + stop.Seq, Seq: stop.Seq, Status: "backlog", Labeled: true,
					Cause: "backlog", By: backlogStopRoot, BySeq: stop.Seq, Actor: actor, Parent: stop.Parent},
				Resumed: &report.TaskLifecycleEvent{ID: 1000 + todo.Seq, Seq: todo.Seq, Status: "todo", Labeled: true,
					By: backlogStopRoot, BySeq: stop.Seq, ClearsSeq: stop.Seq, Actor: actor, Parent: todo.Parent},
				Readmission: &report.TaskReadmission{},
			}
			if tc.refuseRanges {
				rig.w.dispatch = &approvalTodoEvents{backlogStopDispatch: rig.client, todoID: 1000 + approvalTodo.Seq}
			}
			rig.w.taskIssues.client = approvalTodoSnapshot{backlogStopTasks: tasks, lifecycle: lifecycle}
			reconcile := func(event intake.DispatchIssue, lifecycle bool) error {
				hint := intake.IssueHint{Issue: event.Key, Event: 1000 + event.Seq, Revision: event.Seq, Kind: "issue.updated", Lifecycle: lifecycle}
				return rig.w.taskIssues.reconcile(ctx, hint)
			}
			deliver := func(event intake.DispatchIssue, lifecycle bool) {
				t.Helper()
				if err := reconcile(event, lifecycle); err != nil {
					t.Fatalf("reconcile revision %d: %v", event.Seq, err)
				}
			}
			check := func() {
				t.Helper()
				got := readIssue(t, rig.w.pool, backlogStopRoot)
				t.Logf("approval Todo %d, person Todo %d: hold %q, generation %d, readmitted %d, cursor %d",
					approvalTodo.Seq, todo.Seq, got.StoppedBy, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq)
				if got.StoppedBy != "" || got.Generation != stopped.Generation+1 || got.ReadmittedSeq != todo.Seq {
					t.Fatal("the later person's Todo did not exclusively cause readmission")
				}
				if tc.linked && (got.Tree != stopped.Tree || intake.ParentKey(got.Parent) != backlogStopWaiting) {
					t.Fatalf("the later Todo changed the root or its plain parent link: %+v", got)
				}
				if tc.fullCap || tc.paused {
					if got.Status != "todo" {
						t.Fatalf("the readmitted root did not wait at Todo: %+v", got)
					}
					checkSlots()
				}
			}
			_, _, before, _ := rig.client.reads()
			if tc.refuseAdmission {
				queue := rig.w.taskIssues
				handlers := queue.lifecycleHandlers
				queue.lifecycleHandlers = []intake.Handler{rig.w.engine}
				err := reconcile(title, false)
				queue.lifecycleHandlers = handlers
				if err == nil || !strings.Contains(err.Error(), "the Todo did not readmit generation") {
					t.Fatalf("want the hold release to fail with readmission, got %v", err)
				}
				got := readIssue(t, rig.w.pool, backlogStopRoot)
				if got.StoppedBy != stopped.StoppedBy || got.StopSeq != stopped.StopSeq ||
					got.Generation != stopped.Generation || got.LastDispatchSeq != stopped.LastDispatchSeq {
					t.Fatalf("a refused admission changed the held root: %+v", got)
				}
				id := intake.DispatchEventID(1000 + todo.Seq)
				applied, err := intake.Applied(ctx, rig.w.pool, "dispatch", []string{id})
				if err != nil || applied[id] {
					t.Fatalf("the refused Todo was marked applied: %v (%v)", applied, err)
				}
				var askerStillHeld bool
				if err := rig.w.pool.QueryRow(ctx, `select exists (select from own_write_askers where issue = $1 and landed_seq = $2)`,
					backlogStopRoot, approvalTodo.Seq).Scan(&askerStillHeld); err != nil || !askerStillHeld {
					t.Fatalf("the refused Todo consumed the earlier approval's asker: %v (%v)", askerStillHeld, err)
				}
			}
			deliver(title, false)
			check()
			if _, _, after, _ := rig.client.reads(); after[backlogStopRoot] != before[backlogStopRoot] {
				t.Fatalf("recovering the person's Todo read the event range %d times", after[backlogStopRoot]-before[backlogStopRoot])
			}
			deliver(approvalTodo, true)
			deliver(todo, true)
			check()
		})
	}
}
