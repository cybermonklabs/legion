package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
			if got.String() != tc.want || ok != tc.ok {
				t.Fatalf("MergingTask = %q, %v, want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
	stored := &StoredPlan{Tasks: []PlanTask{task("a"), task("b", "a")}}
	if got, ok := stored.TaskOf(TaskID{id: "b"}); !ok || !reflect.DeepEqual(got, stored.Tasks[1]) {
		t.Fatalf("TaskOf(b) = %+v, %v, want task b", got, ok)
	}
	if got, ok := stored.TaskOf(TaskID{id: "c"}); ok || !reflect.DeepEqual(got, PlanTask{}) {
		t.Fatalf("TaskOf(c), a task the plan does not hold = %+v, %v, want none", got, ok)
	}
	var none *StoredPlan
	if got, ok := none.TaskOf(TaskID{id: "a"}); ok || !reflect.DeepEqual(got, PlanTask{}) {
		t.Fatalf("TaskOf(a) of no plan = %+v, %v, want none", got, ok)
	}
	if got, ok := stored.TaskOf(TaskID{}); ok || !reflect.DeepEqual(got, PlanTask{}) {
		t.Fatalf("TaskOf of the zero task = %+v (%t), want no task", got, ok)
	}
}

// A task stands where its place's phase is (at), and a held or a stopped task stands held from
// that phase: for its hold's reason, or for its stop (HoldTaskStopped). It is the one reading of a
// task's standing, which the workflow's copy of an issue read for one task and the derivation of
// an issue's phase from its tasks each take.
func TestATaskStandsAtItsPlaceOrHeldFromIt(t *testing.T) {
	for _, tc := range []struct {
		state  TaskState
		reason HoldReason
		want   phase.Phase
		hold   *Hold
	}{
		{TaskRunning, "", phase.Testing, nil},
		{TaskHeld, "", phase.Held, &Hold{From: phase.Testing}},
		{TaskHeld, HoldEscalated, phase.Held, &Hold{From: phase.Testing, Reason: HoldEscalated}},
		{TaskStopped, "", phase.Held, &Hold{From: phase.Testing, Reason: HoldTaskStopped}},
		{TaskWaiting, "", phase.Testing, nil},
	} {
		got, hold := TaskStanding(phase.Testing, tc.state, tc.reason)
		if got != tc.want || !reflect.DeepEqual(hold, tc.hold) {
			t.Fatalf("TaskStanding(testing, %s, %q) = %s, %+v, want %s, %+v", tc.state, tc.reason, got, hold, tc.want, tc.hold)
		}
	}
}

// StartHeldByChildren is the one rule of whether a task's start at a phase is held by its issue's
// wait on its open children: the issue stands in awaiting_children holding a wait (issueStandsAt),
// the task is running where the run has plan rows (StandingOfTask), and the phase matches the
// task's own HeldStart where any task holds one (StoredPlan.HoldsStarts), else ChildrenWait.Start.
func TestStartHeldByChildren(t *testing.T) {
	wait := &ChildrenWait{Start: phase.Reviewing, Task: "Review.", Reason: "a child is open"}
	waiting := Issue{Key: planIssue, Phase: phase.AwaitingChildren, ChildrenWait: wait}
	multi := &StoredPlan{Tasks: []PlanTask{
		{Task: "a", State: TaskRunning, HeldStart: HeldStart{Start: phase.Reviewing, Task: "Review a.", Reason: "a child is open"}},
		{Task: "b", State: TaskRunning},
		{Task: "h", State: TaskHeld, HeldStart: HeldStart{Start: phase.Reviewing, Task: "Review h.", Reason: "a child is open"}},
	}}
	one := &StoredPlan{Tasks: []PlanTask{
		{Task: "a", State: TaskRunning},
		{Task: "h", State: TaskHeld},
	}}
	for _, tc := range []struct {
		name   string
		issue  Issue
		stored *StoredPlan
		task   string
		at     phase.Phase
		want   bool
	}{
		{name: "issue not in awaiting_children even with ChildrenWait set",
			issue: Issue{Key: planIssue, Phase: phase.Implementing, ChildrenWait: wait}, stored: multi, task: "a", at: phase.Reviewing, want: false},
		{name: "issue in awaiting_children with nil ChildrenWait",
			issue: Issue{Key: planIssue, Phase: phase.AwaitingChildren}, stored: multi, task: "a", at: phase.Reviewing, want: false},
		{name: "multi-task plan, task holds that phase",
			issue: waiting, stored: multi, task: "a", at: phase.Reviewing, want: true},
		{name: "multi-task plan, task holds another phase",
			issue: waiting, stored: multi, task: "a", at: phase.Testing, want: false},
		{name: "multi-task plan, another task holds no start",
			issue: waiting, stored: multi, task: "b", at: phase.Reviewing, want: false},
		{name: "multi-task plan, empty phase is never held",
			issue: waiting, stored: multi, task: "b", at: "", want: false},
		{name: "multi-task plan, held task is not running",
			issue: waiting, stored: multi, task: "h", at: phase.Reviewing, want: false},
		{name: "multi-task plan, unknown task",
			issue: waiting, stored: multi, task: "z", at: phase.Reviewing, want: false},
		{name: "plan with no task-held starts, running task at ChildrenWait.Start",
			issue: waiting, stored: one, task: "a", at: phase.Reviewing, want: true},
		{name: "plan with no task-held starts, running task at another phase",
			issue: waiting, stored: one, task: "a", at: phase.Implementing, want: false},
		{name: "plan with no task-held starts, held task is not running",
			issue: waiting, stored: one, task: "h", at: phase.Reviewing, want: false},
		{name: "nil plan at ChildrenWait.Start",
			issue: waiting, stored: nil, task: "default", at: phase.Reviewing, want: true},
		{name: "nil plan at another phase",
			issue: waiting, stored: nil, task: "default", at: phase.Implementing, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := StartHeldByChildrenNoPlanRows(tc.issue, tc.at)
			if tc.stored != nil {
				got = StartHeldByChildren(tc.issue, tc.stored, TaskID{id: tc.task}, tc.at)
			}
			if got != tc.want {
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
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutIssue(ctx, tx, noPlan))
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Build the gadget.", State: TaskWaiting},
		}, nil)
		if _, err := records.AssignTaskBranch(ctx, tx, planIssue, issue.Generation, "a"); err != nil {
			t.Fatalf("give task a its branch: %v", err)
		}
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, alone))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got, err := records.PullRequestOfTask(ctx, tx, planIssue, "a"); err != nil || got == nil || got.Number != a.Number {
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
