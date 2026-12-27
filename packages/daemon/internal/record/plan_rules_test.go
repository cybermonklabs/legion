package record_test

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheTaskThatMergesAndATaskByItsIdAreOneRuleEach(t *testing.T) {
	t.Parallel()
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
		{"the only sink vetoes and no other task merges", []PlanTask{task("a"), {Task: "b", Needs: []string{"a"}, MergeVeto: true}}, "", false},
		{"the only sink vetoes and a needed task merges", []PlanTask{{Task: "a", Merges: true}, {Task: "b", Needs: []string{"a"}, MergeVeto: true}}, "a", true},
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
		{"a single sink vetoes its merge", &StoredPlan{Tasks: []PlanTask{task("a", TaskDone, step),
			{Task: "b", State: TaskRunning, Place: step, Needs: []string{"a"}, MergeVeto: true}}}, true, true},
		{"two tasks no task needs, each waiting", &StoredPlan{Tasks: []PlanTask{task("a", TaskWaiting, TaskPlace{}), task("b", TaskWaiting, TaskPlace{})}}, false, false},
		{"a running at its merge with b done", &StoredPlan{Tasks: []PlanTask{task("a", TaskRunning, merge), task("b", TaskDone, step)}}, false, true},
		{"the only task at its merge vetoes it", &StoredPlan{Tasks: []PlanTask{
			{Task: "a", State: TaskRunning, Place: merge, MergeVeto: true}, task("b", TaskDone, step)}}, false, false},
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

func TestMissingPullRequestDoesNotMovePreparationToTheReviewer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		second   PlanStep
		position int
		want     int
	}{
		{name: "first tester", second: PlanStep{Position: 2, Role: "reviewer", Type: plan.TypeReview}, position: 1, want: 1},
		{name: "later reviewer", second: PlanStep{Position: 2, Role: "reviewer", Type: plan.TypeReview}, position: 2, want: 1},
		{name: "later planner", second: PlanStep{Position: 2, Role: "planner", Type: plan.TypePlanning}, position: 2, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := &StoredPlan{
				Tasks: []PlanTask{{Task: "a"}, {Task: "b"}, {Task: "join", Needs: []string{"a", "b"}}},
				Steps: map[string][]PlanStep{"join": {{Position: 1, Role: "tester", Type: plan.TypeTesting}, tc.second}},
			}
			place := TaskPlace{Kind: PlaceStep, Position: tc.position}
			if got := stored.PreparesAt("join", place, PullRequestSnapshot{Known: true}); got != tc.want {
				t.Fatalf("start at position %d without a pull request prepares at %d, want %d", tc.position, got, tc.want)
			}
		})
	}
}

// R12 gives preparation to the agent that produced or joined the work, never to a check-only
// consumer because it launches first. The second and third cases are the negative controls: a rule
// that simply named step 1 would prepare in both (INFRA-3570 R12, verification-md's merge check).
func TestPreparationGoesToTheAgentThatProducedOrJoinedTheWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		task  PlanTask
		steps []PlanStep
		want  int
	}{
		{name: "the joining first step prepares, since it joins the work",
			task:  PlanTask{Task: "join", Needs: []string{"a", "b"}},
			steps: []PlanStep{{Position: 1, Role: "tester", Type: plan.TypeTesting}, {Position: 2, Role: "reviewer", Type: plan.TypeReview}},
			want:  1},
		{name: "a later producer prepares, not the check-only step that launches first",
			task:  PlanTask{Task: "join", Needs: []string{"a", "b"}},
			steps: []PlanStep{{Position: 1, Role: "tester", Type: plan.TypeTesting}, {Position: 2, Role: "porter", Type: plan.TypeImplementation}},
			want:  2},
		{name: "a check-only consumer of one input prepares nothing: its work is unchanged",
			task:  PlanTask{Task: "join", Needs: []string{"a"}},
			steps: []PlanStep{{Position: 1, Role: "tester", Type: plan.TypeTesting}, {Position: 2, Role: "reviewer", Type: plan.TypeReview}},
			want:  0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := &StoredPlan{
				Tasks: []PlanTask{{Task: "a"}, {Task: "b"}, tc.task},
				Steps: map[string][]PlanStep{"join": tc.steps},
			}
			place := TaskPlace{Kind: PlaceStep, Position: 1}
			if got := stored.PreparesAt("join", place, PullRequestSnapshot{Known: true}); got != tc.want {
				t.Fatalf("the plan prepares the branch of join at step %d, want %d", got, tc.want)
			}
		})
	}
}

// R24 tests authorship of each included implementation, not who prepared the branch. On the three
// shapes whose preparer is their task's only checker, a joiner that wrote neither input may attest
// both of them: preparing the branch disqualifies nobody.
//
// The other half of R24, that a joiner which authored an input may not satisfy that input with its
// own pass, is NOT asserted here because the engine does not carry it. Measured on all three
// shapes with the author's step given the joiner's own agent key: AttestedInputs returns [a c]
// where R24 wants [c]. ImplementationInputs walks the needs with no reference to any agent, and
// plan.Step.Attests reads only the role, the owner key and the step type, so no code path compares
// an attester with the author of the work it attests. Asserting the current answer here would
// certify that gap, so it is reported instead.
func TestAJoinersPassCountsForWorkItDidNotAuthor(t *testing.T) {
	t.Parallel()
	joinSteps := map[string][]PlanStep{
		"reviewer:prep":             {{Task: "join", Position: 1, Role: "reviewer", Type: plan.TypeReview, AgentKey: "prep"}},
		"reviewer:prep tester:prep": {{Task: "join", Position: 1, Role: "reviewer", Type: plan.TypeReview, AgentKey: "prep"}, {Task: "join", Position: 2, Role: "tester", Type: plan.TypeTesting, AgentKey: "prep"}},
		"tester:prep":               {{Task: "join", Position: 1, Role: "tester", Type: plan.TypeTesting, AgentKey: "prep"}},
	}
	for shape, steps := range joinSteps {
		t.Run(shape, func(t *testing.T) {
			stored := &StoredPlan{
				TaskAttestations: true,
				Tasks:            []PlanTask{{Task: "a"}, {Task: "c"}, {Task: "join", Needs: []string{"a", "c"}}},
				Steps: map[string][]PlanStep{
					"a":    {{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "impl-a"}},
					"c":    {{Task: "c", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "impl-c"}},
					"join": steps,
				},
			}
			if got := stored.AttestedInputs("join", 1); !slices.Equal(got, []string{"a", "c"}) {
				t.Fatalf("the pass of %s step 1 attests %v, want both inputs it did not author", shape, got)
			}
		})
	}
}

func TestATaskStandsAtItsPlaceOrHeldFromIt(t *testing.T) {
	t.Parallel()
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

func TestAPlanWithNoTaskThatMergesHasNoMergePullRequest(t *testing.T) {
	t.Parallel()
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
