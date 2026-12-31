package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// backlogReopenRig is one labeled issue in a real scratch Dispatch with one selected checking task,
// and a daemon that reads it through the same queue and reconcile a delivered event reaches.
type backlogReopenRig struct {
	t      *testing.T
	ctx    context.Context
	board  *scratchDispatch
	client *dispatch.HTTPClient
	w      *workflowRuntime
	queue  *taskIssueQueue
	rt     *fake.Runtime
	issue  string
}

const backlogReopenTask = "check"

func newBacklogReopenRig(t *testing.T) *backlogReopenRig {
	t.Helper()
	const project = "LEGION"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Backlog reopen proof"}, nil, asPerson)
	var issue scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Started task", "labels": []string{"legion"}}, &issue, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]string{"status": "in_progress"}, nil, asPerson)
	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	client := daemonDispatchClient(cfg, transport, "", quietLogger())
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Started task', 'testing', 1, 'in_progress', 'A', 1)`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatal(err)
	}
	plan, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
			{ID: backlogReopenTask, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)},
		},
	})
	if err != nil || len(plan.Tasks) != 1 {
		t.Fatalf("select the checking task: %+v, %v", plan, err)
	}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: client, dispatchProject: project, projectID: "legion",
		log: quietLogger(), now: time.Now, records: record.NewStore()}
	r := &backlogReopenRig{t: t, ctx: ctx, board: board, client: client, w: w, issue: issue.Key}
	r.restart()
	return r
}

// restart replaces the daemon's runtime and queue over the same stores, as a new daemon process.
func (r *backlogReopenRig) restart() {
	r.t.Helper()
	process := newIssueRig(r.t)
	process.sup.store, process.sup.deps.Store, process.sup.deps.Specs = r.w.bootStore, r.w.bootStore, custodyPlacementSpecs{}
	w := &workflowRuntime{pool: r.w.pool, bootStore: r.w.bootStore, dispatch: r.client, dispatchProject: r.w.dispatchProject,
		projectID: r.w.projectID, log: quietLogger(), now: time.Now, records: record.NewStore(), outbox: &outbox{supervisor: process.sup}}
	queue, err := newTaskIssueQueue(w, r.client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
	if err != nil {
		r.t.Fatal(err)
	}
	w.taskIssues = queue
	r.w, r.queue, r.rt = w, queue, process.rt
}

// launches names the number of the attempt's latest local launch, zero for none.
func (r *backlogReopenRig) launches(attempt string) int {
	r.t.Helper()
	_, slot := r.read()
	launch, found, err := r.w.bootStore.LatestTaskLaunch(r.ctx, r.issue, slot.Key, attempt)
	if err != nil {
		r.t.Fatal(err)
	}
	if !found {
		return 0
	}
	return int(launch.Launch)
}

func (r *backlogReopenRig) read() (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, slot := range snapshot.Tasks {
		if slot.ID == backlogReopenTask {
			return snapshot, slot
		}
	}
	r.t.Fatalf("%s has no slot for %s: %+v", r.issue, backlogReopenTask, snapshot.Tasks)
	return snapshot, dispatch.WorkflowTaskSlot{}
}

func (r *backlogReopenRig) reconcile(why string) {
	r.t.Helper()
	snapshot, _ := r.read()
	if err := r.w.applyTaskSnapshot(r.ctx, snapshot, r.client, nil); err != nil {
		r.t.Fatalf("reconcile %s %s: %v", r.issue, why, err)
	}
}

// attempts names every attempt Dispatch holds for the task, and the current one with its team.
func (r *backlogReopenRig) attempts() (all []string, current, team string) {
	r.t.Helper()
	snapshot, slot := r.read()
	for _, a := range snapshot.Attempts {
		if a.TaskKey != slot.Key {
			continue
		}
		all = append(all, a.ID)
		if a.Current {
			if current != "" {
				r.t.Fatalf("%s has two current attempts for %s", r.issue, slot.Key)
			}
			current, team = a.ID, a.TeamRun
		}
	}
	return all, current, team
}

// move commits a person's status change and returns the hint of its committed event.
func (r *backlogReopenRig) move(status string) intake.IssueHint {
	r.t.Helper()
	before, err := r.client.IssueRow(r.ctx, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]any{"status": status}, nil, asPerson)
	events, err := r.client.EventsAfter(r.ctx, r.issue, before.LastSeq)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatal(err)
		}
		if event.Type == "issue.updated" {
			return intake.IssueHint{Issue: r.issue, Event: event.ID, Revision: event.Seq, Kind: event.Type, Lifecycle: true}
		}
	}
	r.t.Fatalf("Dispatch recorded no issue.updated for the move of %s to %s", r.issue, status)
	return intake.IssueHint{}
}

func (r *backlogReopenRig) receive(hint intake.IssueHint) {
	r.t.Helper()
	if err := r.queue.reconcile(r.ctx, hint); err != nil {
		r.t.Fatalf("apply the committed move of %s at %d: %v", r.issue, hint.Revision, err)
	}
}

func (r *backlogReopenRig) stoppedBy() string {
	r.t.Helper()
	var by string
	if err := r.w.pool.QueryRow(r.ctx, `select stopped_by from issues where key = $1`, r.issue).Scan(&by); err != nil {
		r.t.Fatal(err)
	}
	return by
}

// openWhileParked checks that the stopped team's grant is open in Dispatch, holds no attempt and
// keeps the original attempt in its history, while the issue is still parked.
func (r *backlogReopenRig) openWhileParked(original string) {
	r.t.Helper()
	snapshot, slot := r.read()
	all, current, _ := r.attempts()
	if snapshot.Status != "backlog" || r.stoppedBy() != r.issue {
		r.t.Fatalf("premise: %s must still be parked by its own Backlog move: status %s, stopped by %q", r.issue, snapshot.Status, r.stoppedBy())
	}
	if slot.ClosedAt != nil || slot.Attempt != "" || current != "" {
		r.t.Fatalf("after its agents ended, the stopped task is not open again while parked (R57): closed at %v, held attempt %q, current %q",
			slot.ClosedAt, slot.Attempt, current)
	}
	if !slices.Contains(all, original) || len(all) != 1 {
		r.t.Fatalf("while parked the task has attempts %v, want only the original %s and no start", all, original)
	}
}

func TestAStoppedTaskOpensWhileParkedAndRunsOnceAfterTheTodo(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRig(t)
	r.reconcile("to start the task")
	_, original, team := r.attempts()
	if original == "" || team == "" {
		t.Fatalf("the task must start with known custody: attempt %q, team %q", original, team)
	}
	r.receive(r.move("backlog"))
	if by := r.stoppedBy(); by != r.issue {
		t.Fatalf("the person's Backlog move left %s stopped by %q", r.issue, by)
	}
	r.reconcile("while parked")
	r.openWhileParked(original)
	r.reconcile("again while parked")
	r.openWhileParked(original)

	todo := r.move("todo")
	r.receive(todo)
	if by := r.stoppedBy(); by != "" {
		t.Fatalf("the person's todo left %s stopped by %q", r.issue, by)
	}
	r.move("in_progress")
	r.reconcile("after the todo")
	all, resumed, resumedTeam := r.attempts()
	if resumed == "" || resumed == original || resumedTeam != team || len(all) != 2 {
		t.Fatalf("after the todo the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s",
			all, resumed, resumedTeam, team, original)
	}
	r.reconcile("to launch the new attempt")
	if n, spawns := r.launches(resumed), len(r.rt.CallsOf("Spawn")); n != 1 || spawns != 1 {
		t.Fatalf("the new attempt %s has launch %d and the runtime %d spawns, want one launch", resumed, n, spawns)
	}
	r.receive(todo)
	r.reconcile("after a second delivery of the todo")
	if again, current, _ := r.attempts(); current != resumed || len(again) != 2 {
		t.Fatalf("a second delivery of the same todo left attempts %v with current %q, want only %s besides %s", again, current, resumed, original)
	}
	if n, spawns := r.launches(resumed), len(r.rt.CallsOf("Spawn")); n != 1 || spawns != 1 {
		t.Fatalf("a second delivery of the same todo left launch %d and %d spawns, want the one launch", n, spawns)
	}
	t.Logf("attempt %s of team %s ended at the Backlog move; the task opened while parked; the todo started attempt %s once",
		original, team, resumed)
}

// A grant that a stop closed and nothing opened, after a crash between the close and the open or by
// an earlier build, opens on the next read of the issue once its agents have ended, by a new daemon.
func TestAStoppedTaskClosedWithoutItsOpenOpensOnTheNextRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		resume bool
	}{
		{name: "still parked"},
		{name: "resumed before the open", resume: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRig(t)
			r.reconcile("to start the task")
			_, original, team := r.attempts()
			r.receive(r.move("backlog"))
			snapshot, slot := r.read()
			if err := r.w.releaseTaskGrant(r.ctx, r.client, snapshot, slot, team, ""); err != nil {
				t.Fatalf("close the grant and end its agents as the daemon did before it crashed: %v", err)
			}
			if _, closed := r.read(); closed.ClosedAt == nil || closed.Attempt != original {
				t.Fatalf("premise: the stop must leave the grant closed on %s: %+v", original, closed)
			}
			r.restart()
			if row.resume {
				r.receive(r.move("todo"))
				r.move("in_progress")
			}
			r.reconcile("after the restart")
			if !row.resume {
				r.openWhileParked(original)
				return
			}
			if _, opened := r.read(); opened.ClosedAt != nil {
				t.Fatalf("the resumed issue's read left the closed grant closed: %+v", opened)
			}
			r.reconcile("after the open")
			all, resumed, resumedTeam := r.attempts()
			if resumed == "" || resumed == original || resumedTeam != team || len(all) != 2 {
				t.Fatalf("after the open the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s",
					all, resumed, resumedTeam, team, original)
			}
		})
	}
}

// The todo of a stopped issue starts nothing on a task that an outside team took while it was
// parked: the task is that team's until its own release (R57, a repeated request does not return the
// task to its former holder).
func TestTheTodoTakesNothingFromAnOutsideTeamThatTookTheOpenTask(t *testing.T) {
	t.Parallel()
	const issue, team, outside, outsideIssue = "LEGION-41", "team-of-the-issue", "team-outside", "LEGION-77"
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Plan:  &dispatch.WorkflowPlan{ID: "selected", Tasks: []dispatch.WorkflowTask{{ID: backlogReopenTask, Role: "tester"}}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: backlogReopenTask, Key: backlogReopenTask, TeamRun: outside, Attempt: "outside-attempt", LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "original-attempt", TaskKey: backlogReopenTask, TeamRun: team},
			{ID: "outside-attempt", TaskKey: backlogReopenTask, TeamRun: outside, TeamIssue: outsideIssue, Current: true},
		}}
	facts, _, _ := taskGraphInputs(snapshot, taskIssueFacts{admitted: true, generation: 1}, team, time.Now())
	if !facts.Runnable || facts.Stopped {
		t.Fatalf("premise: the resumed issue runs: %+v", facts)
	}
	for _, action := range taskgraph.Decide(facts) {
		if action.Task == backlogReopenTask {
			t.Fatalf("the resumed team acts on the task an outside team holds: %+v", action)
		}
	}
	snapshot.Tasks[0] = dispatch.WorkflowTaskSlot{ID: backlogReopenTask, Key: backlogReopenTask, Ready: true}
	facts, _, _ = taskGraphInputs(snapshot, taskIssueFacts{admitted: true, generation: 1, stoppedBy: issue}, team, time.Now())
	for _, action := range taskgraph.Decide(facts) {
		if action.Task == backlogReopenTask {
			t.Fatalf("the stopped team acts on the open task while parked: %+v", action)
		}
	}
}
