package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The task that merges is one rule (StoredPlan.MergingTask): the one task no task needs, whatever
// the plan's count of tasks, and none where no task, or more than one, is such a task. A task is
// read by its id through one lookup (StoredPlan.TaskOf), which a plan that is not there answers
// with no task.
func TestTheTaskThatMergesAndATaskByItsIdAreOneRuleEach(t *testing.T) {
	task := func(id string, needs ...string) PlanTask { return PlanTask{Task: id, Needs: needs} }
	for _, tc := range []struct {
		name  string
		tasks []PlanTask
		want  string
		ok    bool
	}{
		{"a plan of one task", []PlanTask{task("a")}, "a", true},
		{"a plan of one task that needs a task it does not hold", []PlanTask{task("a", "z")}, "a", true},
		{"b needs a", []PlanTask{task("a"), task("b", "a")}, "b", true},
		{"c needs a and b", []PlanTask{task("a"), task("b"), task("c", "a", "b")}, "c", true},
		{"two tasks no task needs", []PlanTask{task("a"), task("b")}, "", false},
		{"no task", nil, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := (&StoredPlan{Tasks: tc.tasks}).MergingTask()
			if got != tc.want || ok != tc.ok {
				t.Fatalf("MergingTask = %q, %v, want %q, %v", got, ok, tc.want, tc.ok)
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

// A plan of an earlier generation is carried to a new one by one of two rules (CanCarryPlan). A copy
// from its start, which starts each task again, takes a plan of two or more tasks only where at most
// one task no task needs. A copy that keeps each task where it stood takes one only where a task
// takes the merge as the rows stand (MergingTaskOf): of two tasks no task needs, the one at its merge
// with the other done or left. No plan, and a plan of one task, are taken by both.
//
// The fault it catches is a copy from its start judged on the places of the earlier run's rows (its
// control: CanCarryPlan reading MergingTaskOf for both copies, under which a at its merge with b done
// or left is taken from its start, where neither task stands at its merge any more).
func TestAPlanIsCarriedFromItsStartWithOneSinkAndWithItsRunWhereATaskTakesTheMerge(t *testing.T) {
	t.Parallel()
	task := func(id string, state TaskState, place TaskPlace, needs ...string) PlanTask {
		return PlanTask{Task: id, State: state, Place: place, Needs: needs}
	}
	merge, step := TaskPlace{Kind: PlaceMerge}, TaskPlace{Kind: PlaceStep, Position: 1}
	for _, tc := range []struct {
		name               string
		plan               *StoredPlan
		fromStart, withRun bool
	}{
		{"no plan", nil, true, true},
		{"a plan of one task", &StoredPlan{Tasks: []PlanTask{task("a", TaskDone, step)}}, true, true},
		{"b needs a", &StoredPlan{Tasks: []PlanTask{task("a", TaskDone, step), task("b", TaskRunning, step, "a")}}, true, true},
		{"two tasks no task needs, each waiting", &StoredPlan{Tasks: []PlanTask{task("a", TaskWaiting, TaskPlace{}), task("b", TaskWaiting, TaskPlace{})}}, false, false},
		{"a running at its merge with b done", &StoredPlan{Tasks: []PlanTask{task("a", TaskRunning, merge), task("b", TaskDone, step)}}, false, true},
		{"a done at its merge with b left", &StoredPlan{Tasks: []PlanTask{task("a", TaskDone, merge), task("b", TaskLeft, step)}}, false, true},
		{"a at its merge with b still at a step", &StoredPlan{Tasks: []PlanTask{task("a", TaskRunning, merge), task("b", TaskRunning, step)}}, false, false},
		{"a and b each at its merge", &StoredPlan{Tasks: []PlanTask{task("a", TaskRunning, merge), task("b", TaskRunning, merge)}}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanCarryPlan(tc.plan, false); got != tc.fromStart {
				t.Errorf("CanCarryPlan from its start = %t, want %t", got, tc.fromStart)
			}
			if got := CanCarryPlan(tc.plan, true); got != tc.withRun {
				t.Errorf("CanCarryPlan with its run = %t, want %t", got, tc.withRun)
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
// failing for every issue it was asked with (the one rule, StoredPlan.MergingTask).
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
		got, err := records.MergePullRequest(ctx, tx, planIssue)
		if err != nil || got != nil {
			t.Fatalf("the merge pull request of %s, whose plan has two tasks no task needs = %+v, %v, want none", planIssue, got, err)
		}
		row, err := records.MergePullRequestRow(ctx, tx, planIssue)
		if err != nil || row != nil {
			t.Fatalf("the row of the merge pull request of %s, whose plan has two tasks no task needs = %+v, %v, want none", planIssue, row, err)
		}
		merges, err := records.PullRequestsOf(ctx, tx, []string{planIssue, noPlan.Key})
		if err != nil || len(merges) != 1 || merges[noPlan.Key].Number != alone.Number {
			t.Fatalf("the merge pull requests of %s and %s = %+v, %v, want #%d of %s alone", planIssue, noPlan.Key, merges, err, alone.Number, noPlan.Key)
		}
	})
}
