package record_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The tasks that merge are one rule (StoredPlan.MergingTasks): of the tasks that implement, each
// task no task needs, and a needed task only where it says it merges, in id order, whatever the
// plan's count of tasks, and none where the plan holds no task. A task is read by its id through
// one lookup (StoredPlan.TaskOf), which a plan that is not there answers with no task.
func TestTheTasksThatMergeAndATaskByItsIdAreOneRuleEach(t *testing.T) {
	task := func(id string, needs ...string) PlanTask { return PlanTask{Task: id, Needs: needs} }
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		want  []string
	}{
		{"a plan of one task", []PlanTask{task("a")}, []string{"a"}},
		{"a plan of one task that needs a task it does not hold", []PlanTask{task("a", "z")}, []string{"a"}},
		{"b needs a", []PlanTask{task("a"), task("b", "a")}, []string{"b"}},
		{"c needs a and b", []PlanTask{task("a"), task("b"), task("c", "a", "b")}, []string{"c"}},
		{"b needs a, which says it merges", []PlanTask{{Task: "a", Merges: true}, task("b", "a")}, []string{"a", "b"}},
		{"two tasks no task needs", []PlanTask{task("b"), task("a")}, []string{"a", "b"}},
		{"no task", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := map[string][]PlanStep{}
			for _, each := range tc.tasks {
				steps[each.Task] = []PlanStep{{Task: each.Task, Position: 1, Role: "implementer", Type: plan.TypeImplementation}}
			}
			if got := (&StoredPlan{Tasks: tc.tasks, Steps: steps}).MergingTasks(); !slices.Equal(got, tc.want) {
				t.Fatalf("MergingTasks = %q, want %q", got, tc.want)
			}
		})
	}
	stored := &StoredPlan{Tasks: []PlanTask{task("a"), task("b", "a")}}
	if got, ok := stored.TaskOf("b"); !ok || !reflect.DeepEqual(got, stored.Tasks[1]) {
		t.Fatalf("TaskOf(b) = %+v, %v, want task b", got, ok)
	}
	if got, ok := stored.TaskOf("c"); ok || !reflect.DeepEqual(got, PlanTask{}) {
		t.Fatalf("TaskOf(c), a task the plan does not hold = %+v, %v, want none", got, ok)
	}
	var none *StoredPlan
	if got, ok := none.TaskOf("a"); ok || !reflect.DeepEqual(got, PlanTask{}) {
		t.Fatalf("TaskOf(a) of no plan = %+v, %v, want none", got, ok)
	}
}

// A task with no work merges nowhere. Missing steps do not prove absence of work.
// Work can come from implementation, transitive needs, declared parts, or a bound child.
// An inline group needs its branch before its parts exist, even though it has no work yet.
func TestATaskWithNoWorkMergesNowhere(t *testing.T) {
	t.Parallel()
	accept := []PlanStep{{Task: "a", Position: 1, Role: "acceptance", AgentKey: "owner", Type: plan.TypeReview}}
	implement := []PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation}}
	for _, tc := range []struct {
		name       string
		stored     StoredPlan
		task       string
		noWork     bool
		needBranch bool
		want       []string
	}{
		{"the owner's acceptance alone", StoredPlan{Tasks: []PlanTask{{Task: "a"}}, Steps: map[string][]PlanStep{"a": accept}}, "a", true, false, nil},
		{"control: a task that implements", StoredPlan{Tasks: []PlanTask{{Task: "a"}}, Steps: map[string][]PlanStep{"a": implement}}, "a", false, true, []string{"a"}},
		{"a plan read without its steps", StoredPlan{Tasks: []PlanTask{{Task: "a"}}}, "a", false, true, []string{"a"}},
		{"an inline group before its sub-owner registers parts",
			StoredPlan{Tasks: []PlanTask{{Task: "a", Owner: "architect"}},
				Steps: map[string][]PlanStep{"a": {{Task: "a", Position: 1, Role: string(claim.RoleSubOwner)}}}}, "a", true, true, nil},
		{"a group with a part",
			StoredPlan{Tasks: []PlanTask{{Task: "a", Owner: "builder"}, {Task: "b", PartOf: "a"}},
				Steps: map[string][]PlanStep{"a": accept}}, "a", false, true, []string{"a"}},
		{"a task with a bound child that has not reported yet",
			StoredPlan{Tasks: []PlanTask{{Task: "a", Owner: "builder"}}, Steps: map[string][]PlanStep{"a": accept},
				SubWorkflowInputs: map[string]map[string]string{"a": nil}}, "a", false, true, []string{"a"}},
		{"the owner's acceptance alone, needing a task that implements",
			StoredPlan{Tasks: []PlanTask{{Task: "a"}, {Task: "b", Needs: []string{"a"}}},
				Steps: map[string][]PlanStep{"a": implement, "b": {{Task: "b", Position: 1, Role: "acceptance", AgentKey: "owner", Type: plan.TypeReview}}}},
			"b", false, true, []string{"b"}},
		{"a review that needs only another review",
			StoredPlan{Tasks: []PlanTask{{Task: "a"}, {Task: "b", Needs: []string{"a"}, Merges: true}},
				Steps: map[string][]PlanStep{"a": accept, "b": {{Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview}}}},
			"b", true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task, ok := tc.stored.TaskOf(tc.task)
			if !ok {
				t.Fatalf("fixture is missing task %q", tc.task)
			}
			if got := tc.stored.NoWork(task.Task); got != tc.noWork {
				t.Fatalf("NoWork(%s) = %t, want %t", task.Task, got, tc.noWork)
			}
			if got := tc.stored.NeedsTaskBranch(task); got != tc.needBranch {
				t.Fatalf("NeedsTaskBranch(%s) = %t, want %t", task.Task, got, tc.needBranch)
			}
			if got := tc.stored.TaskMerges(task); got != slices.Contains(tc.want, task.Task) {
				t.Fatalf("TaskMerges(%s) = %t, want merging tasks %q", task.Task, got, tc.want)
			}
			if got := tc.stored.MergingTasks(); !slices.Equal(got, tc.want) {
				t.Fatalf("MergingTasks = %q, want %q", got, tc.want)
			}
		})
	}
}

// A task stands where its place's phase is (at), and a held or a stopped task stands held from
// that phase: for its hold's reason, or for its stop (HoldTaskStopped). A held or stopped task
// whose hold came from no phase the record knows (PlanTask.HoldOriginUnknown) stands held from no
// phase, for the same reason, though its place at no act derives admitted, and its issue stands at
// held (StandsAtOf), where a hold from admitted stands at admitted; the datum moves no other task.
// It is the one reading of a task's standing, which the workflow's copy of an issue read for one
// task and the derivation of an issue's phase from its tasks each take.
//
// The fault it catches is an unknown origin read as the admitted of no act (its control:
// TaskStanding's `from = ""` read as `from = phase.Admitted`, under which the unknown rows stand
// held from admitted and at admitted).
func TestATaskStandsAtItsPlaceOrHeldFromIt(t *testing.T) {
	for _, tc := range []struct {
		at      phase.Phase
		state   TaskState
		reason  HoldReason
		unknown bool
		want    phase.Phase
		hold    *Hold
		stands  phase.Phase
	}{
		{phase.Testing, TaskRunning, "", false, phase.Testing, nil, phase.Testing},
		{phase.Testing, TaskHeld, "", false, phase.Held, &Hold{From: phase.Testing}, phase.Testing},
		{phase.Testing, TaskHeld, HoldEscalated, false, phase.Held, &Hold{From: phase.Testing, Reason: HoldEscalated}, phase.Testing},
		{phase.Testing, TaskStopped, "", false, phase.Held, &Hold{From: phase.Testing, Reason: HoldTaskStopped}, phase.Testing},
		{phase.Testing, TaskWaiting, "", false, phase.Testing, nil, phase.Testing},
		{phase.Admitted, TaskHeld, "", false, phase.Held, &Hold{From: phase.Admitted}, phase.Admitted},
		{phase.Admitted, TaskHeld, "", true, phase.Held, &Hold{}, phase.Held},
		{phase.Admitted, TaskHeld, HoldEscalated, true, phase.Held, &Hold{Reason: HoldEscalated}, phase.Held},
		{phase.Admitted, TaskStopped, "", true, phase.Held, &Hold{Reason: HoldTaskStopped}, phase.Held},
		{phase.Admitted, TaskWaiting, "", true, phase.Admitted, nil, phase.Admitted},
	} {
		got, hold := TaskStanding(tc.at, tc.state, tc.reason, tc.unknown)
		if got != tc.want || !reflect.DeepEqual(hold, tc.hold) {
			t.Fatalf("TaskStanding(%s, %s, %q, unknown origin %t) = %s, %+v, want %s, %+v", tc.at, tc.state, tc.reason, tc.unknown, got, hold, tc.want, tc.hold)
		}
		if stands := StandsAtOf(got, hold); stands != tc.stands {
			t.Fatalf("TaskStanding(%s, %s, %q, unknown origin %t) stands at %s, want %s", tc.at, tc.state, tc.reason, tc.unknown, stands, tc.stands)
		}
	}
}

// StartHeldByChildren is the one rule of whether a task's start at a phase is held by its issue's
// wait on its open children: the issue holds a wait (WaitsOnChildren, its own record of the wait,
// never the copy of its phase), the task is the wait's owner by its stored identity
// (ChildrenWait.Owner, PlanTask.ID) and running (StandingOfTask), and the phase is the start the
// issue's wait holds (ChildrenWait.Start), whatever the plan's count of tasks. Another running task
// at that phase, a task of the owner's name at another generation and a run with no plan rows,
// whose wait can name no task, hold none. Each id is the one the store's read of the plan gives
// (PlanTask.ID), as the workflow reads it: the plan of planIssue holds a, b and h at generation 1,
// and a at generation 2.
func TestStartHeldByChildren(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ids := map[uint64]map[string]TaskID{}
	inTx(t, st, func(tx pgx.Tx) {
		for generation, tasks := range map[uint64][]string{1: {"a", "b", "h"}, 2: {"a"}} {
			v := PlanVersion{Issue: planIssue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
				GivenBy: planOwner, GivenAt: planGivenAt}
			rows := make([]PlanTask, 0, len(tasks))
			for _, task := range tasks {
				rows = append(rows, PlanTask{Issue: planIssue, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
					State: TaskWaiting})
			}
			putPlan(t, tx, v, rows, nil)
			ids[generation] = map[string]TaskID{}
			for _, task := range tasks {
				ids[generation][task] = taskOf(t, tx, planIssue, generation, task).ID
			}
		}
	})
	idOf := func(task string, generation uint64) TaskID {
		return ids[generation][task]
	}
	wait := &ChildrenWait{Owner: idOf("a", 1), Start: phase.Reviewing, Task: "Review.", Reason: "a child is open"}
	waiting := Issue{Key: planIssue, Generation: 1, Phase: phase.AwaitingChildren, ChildrenWait: wait}
	several := &StoredPlan{Tasks: []PlanTask{
		{ID: idOf("a", 1), Task: "a", State: TaskRunning},
		{ID: idOf("b", 1), Task: "b", State: TaskRunning},
		{ID: idOf("h", 1), Task: "h", State: TaskHeld},
	}}
	one := &StoredPlan{Tasks: []PlanTask{
		{ID: idOf("a", 1), Task: "a", State: TaskRunning},
	}}
	nextGeneration := &StoredPlan{Tasks: []PlanTask{
		{ID: idOf("a", 2), Task: "a", State: TaskRunning},
	}}
	heldOwner := Issue{Key: planIssue, Generation: 1, Phase: phase.AwaitingChildren,
		ChildrenWait: &ChildrenWait{Owner: idOf("h", 1), Start: phase.Reviewing, Task: "Review.", Reason: "a child is open"}}
	for _, tc := range []struct {
		name   string
		issue  Issue
		stored *StoredPlan
		task   string
		at     phase.Phase
		want   bool
	}{
		{name: "issue in awaiting_children with nil ChildrenWait",
			issue: Issue{Key: planIssue, Generation: 1, Phase: phase.AwaitingChildren}, stored: several, task: "a", at: phase.Reviewing, want: false},
		{name: "a phase copy outside awaiting_children does not clear the owner's wait",
			issue: Issue{Key: planIssue, Generation: 1, Phase: phase.Testing, ChildrenWait: wait}, stored: several, task: "a", at: phase.Reviewing, want: true},
		{name: "plan of several tasks, the owner running at ChildrenWait.Start",
			issue: waiting, stored: several, task: "a", at: phase.Reviewing, want: true},
		{name: "plan of several tasks, another running task at ChildrenWait.Start inherits nothing",
			issue: waiting, stored: several, task: "b", at: phase.Reviewing, want: false},
		{name: "plan of several tasks, the owner at another phase",
			issue: waiting, stored: several, task: "a", at: phase.Testing, want: false},
		{name: "plan of several tasks, empty phase is never held",
			issue: waiting, stored: several, task: "a", at: "", want: false},
		{name: "plan of several tasks, a held owner is not running",
			issue: heldOwner, stored: several, task: "h", at: phase.Reviewing, want: false},
		{name: "plan of several tasks, unknown task",
			issue: waiting, stored: several, task: "z", at: phase.Reviewing, want: false},
		{name: "plan of one task, the owner running at ChildrenWait.Start",
			issue: waiting, stored: one, task: "a", at: phase.Reviewing, want: true},
		{name: "plan of one task, the owner at another phase",
			issue: waiting, stored: one, task: "a", at: phase.Implementing, want: false},
		{name: "a task of the owner's name at another generation",
			issue: waiting, stored: nextGeneration, task: "a", at: phase.Reviewing, want: false},
		{name: "nil plan at ChildrenWait.Start",
			issue: waiting, stored: nil, task: "default", at: phase.Reviewing, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StartHeldByChildren(tc.issue, tc.stored, tc.task, tc.at); got != tc.want {
				t.Fatalf("StartHeldByChildren(%s, task %q, %q) = %t, want %t", tc.issue.Phase, tc.task, tc.at, got, tc.want)
			}
		})
	}
}

// A plan whose tasks hold no one task that merges (two tasks no task needs, which plan.Supported
// refuses at register_plan) has no pull request of its merge: each read of it answers none, and
// the read of the merges of several issues answers the others' and none of its, rather than
// failing for every issue it was asked with (the one rule, StoredPlan.MergingTasks).
func TestAPlanWithNoTaskThatMergesHasNoMergePullRequest(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue, noPlan := issueFixture(planIssue), issueFixture("LEGION-209")
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 41)
	alone := taskPullRequest(noPlan.Key, "", "legion/LEGION-209", 43)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Build the gadget.", State: TaskWaiting},
		}, nil)
		if _, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID); err != nil {
			t.Fatalf("give task a its branch: %v", err)
		}
		seedAt(t, tx, issue, issue.Phase)
		seedAt(t, tx, noPlan, phase.Admitted)
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, alone))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got, err := records.PullRequestOfTask(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID); err != nil || got == nil || got.Number != a.Number {
			t.Fatalf("the pull request of task a of %s = %+v, %v, want #%d", planIssue, got, err, a.Number)
		}
		got, err := records.MergePullRequest(ctx, tx, planIssue, "")
		if err != nil || got != nil {
			t.Fatalf("the merge pull request of %s, whose plan has two tasks no task needs = %+v, %v, want none", planIssue, got, err)
		}
		row, err := records.MergePullRequestRow(ctx, tx, planIssue, "")
		if err != nil || row != nil {
			t.Fatalf("the row of the merge pull request of %s, whose plan has two tasks no task needs = %+v, %v, want none", planIssue, row, err)
		}
		merges, err := records.PullRequestsOf(ctx, tx, []string{planIssue, noPlan.Key})
		if err != nil || len(merges) != 1 || merges[noPlan.Key].Number != alone.Number {
			t.Fatalf("the merge pull requests of %s and %s = %+v, %v, want #%d of %s alone", planIssue, noPlan.Key, merges, err, alone.Number, noPlan.Key)
		}
	})
}

func TestJoinUsesTheBoundChildsReportedCommit(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789abcdef0123456789abcdef01"
	issue := Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main"}
	h := PlanTask{Task: "h", Needs: []string{"f"}, SkipsMerge: true}
	stored := StoredPlan{Tasks: []PlanTask{{Task: "f", Owner: "architect"}, h},
		Steps:             map[string][]PlanStep{"h": {{Task: "h", Role: "implementer", Type: plan.TypeImplementation}}},
		SubWorkflowInputs: map[string]map[string]string{"f": {issue.Repo: head}}}
	join, err := stored.JoinOf(issue, h)
	if err != nil {
		t.Fatal(err)
	}
	if join.FromDefault || join.OnJoinBranch || len(join.Needs) != 1 ||
		join.Needs[0].PassedHead != head || join.Needs[0].BranchOf(issue.Key) != head {
		t.Fatalf("join = %+v, want the exact child commit %s, not a branch of the reference", join, head)
	}
	if base, err := stored.BaseOf(issue, "h"); err != nil || base != issue.DefaultBranch {
		t.Fatalf("pull request base = %q (%v), want the default branch, not a commit", base, err)
	}
}
