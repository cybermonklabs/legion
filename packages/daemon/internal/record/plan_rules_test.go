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
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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

func TestStoredMergeDefaultsDistinguishChecksFromProducers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	implementation := PlanStep{Role: planStepOne, Type: plan.TypeImplementation}
	checks := []PlanStep{
		{Role: "probe", Type: plan.TypeTesting},
		{Role: "inspect", Type: plan.TypeReview},
	}
	producer := slices.Concat(checks, []PlanStep{implementation})
	for i, tc := range []struct {
		name            string
		consumerSteps   []PlanStep
		deliveryMerges  bool
		deliveryOptsOut bool
		want            []string
	}{
		{"check-only consumer", checks, false, false, []string{"delivery"}},
		{"producing consumer", producer, false, false, []string{"consumer"}},
		{"legacy consumer with no stored steps", nil, false, false, []string{"consumer"}},
		{"explicit merge despite a producing consumer", producer, true, false, []string{"consumer", "delivery"}},
		{"explicit opt-out despite a check-only consumer", checks, false, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation := uint64(i + 1)
			v := PlanVersion{Issue: planIssue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
				GivenBy: planOwner, GivenAt: planGivenAt}
			tasks := []PlanTask{
				{Issue: planIssue, Generation: generation, Task: "delivery", PlanVersion: 1, State: TaskWaiting,
					Merges: tc.deliveryMerges, DoesNotMerge: tc.deliveryOptsOut},
				{Issue: planIssue, Generation: generation, Task: "consumer", PlanVersion: 1, State: TaskWaiting,
					Needs: []string{"delivery"}, StepsByDefault: len(tc.consumerSteps) == 0},
			}
			steps := []PlanStep{{Issue: planIssue, Generation: generation, Task: "delivery", Position: 1,
				Role: implementation.Role, Type: implementation.Type}}
			for i, step := range tc.consumerSteps {
				step.Issue, step.Generation, step.Task, step.Position = planIssue, generation, "consumer", i+1
				steps = append(steps, step)
			}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.PutPlan(ctx, tx, v, tasks, steps))
				must(t, records.PutPlanRoles(ctx, tx, planIssue, generation, v.Version, []PlanRole{
					{Issue: planIssue, Generation: generation, PlanVersion: v.Version, Role: "probe", Type: plan.TypeTesting},
					{Issue: planIssue, Generation: generation, PlanVersion: v.Version, Role: "inspect", Type: plan.TypeReview},
				}))
				stored := readPlan(t, tx, planIssue, generation)
				if got := stored.MergingTasks(); !slices.Equal(got, tc.want) {
					t.Errorf("stored merging tasks = %q, want %q", got, tc.want)
				}
				for _, id := range []string{"delivery", "consumer"} {
					line := Line(stored.Steps[id], stored.TaskMerges(id))
					if got, want := slices.Contains(line, phase.Merging), slices.Contains(tc.want, id); got != want {
						t.Errorf("stored workflow for %s = %v, want merge present = %t", id, line, want)
					}
				}
			})
		})
	}
}

func TestMergePullRequestReadUsesStoredStepTypes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	issue := issueFixture(planIssue)
	v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].Merges = nil, false
	tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "check", PlanVersion: 1,
		Needs: []string{"a"}, State: TaskWaiting})
	steps = append(steps, PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "check", Position: 1,
		Role: "probe", Type: plan.TypeTesting})
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		putPlan(t, tx, v, tasks, steps)
		branch, err := records.AssignTaskBranch(ctx, tx, tasks[0].ID)
		must(t, err)
		pr := taskPullRequest(issue.Key, "a", branch, 41)
		must(t, records.PutPullRequest(ctx, tx, pr))

		got, err := records.MergeRunPullRequestRows(ctx, tx, issue.Key)
		must(t, err)
		if len(got) != 1 || got[0].Task != "a" || got[0].Number != pr.Number {
			t.Fatalf("the merge pull requests = %+v, want task a's pull request #%d", got, pr.Number)
		}
	})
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

func TestAnUpgradeKeepsTheDeliveryOfAStoredPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	for _, tc := range []struct {
		generation uint64
		carried    bool
	}{{generation: 1}, {generation: 2, carried: true}} {
		inTx(t, st, func(tx pgx.Tx) {
			version := PlanVersion{Issue: planIssue, Generation: tc.generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			tasks := []PlanTask{
				{Issue: planIssue, Generation: tc.generation, Task: "author", PlanVersion: 1, State: TaskPassed},
				{Issue: planIssue, Generation: tc.generation, Task: "inspection", PlanVersion: 1,
					Needs: []string{"author"}, State: TaskPassed},
				{Issue: planIssue, Generation: tc.generation, Task: "delivery", PlanVersion: 1,
					Needs: []string{"inspection"}, State: TaskWaiting},
			}
			if tc.carried {
				tasks[2].State = TaskDone
				tasks[2].Place = TaskPlace{Kind: PlaceMerge}
				tasks = append(tasks, PlanTask{Issue: planIssue, Generation: tc.generation,
					Task: "retired", PlanVersion: 1, State: TaskLeft})
			}
			steps := []PlanStep{
				{Issue: planIssue, Generation: tc.generation, Task: "author", Position: 1,
					Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
				{Issue: planIssue, Generation: tc.generation, Task: "inspection", Position: 1,
					Role: "design", Type: plan.TypeDesign, Agent: "design"},
				{Issue: planIssue, Generation: tc.generation, Task: "delivery", Position: 1,
					Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			}
			putPlan(t, tx, version, tasks, steps)
		})
	}
	down, err := migrations.WayBack(migrations.ExplicitNonMergingTasks)
	must(t, err)
	_, err = st.Pool().Exec(ctx, down)
	must(t, err)
	_, err = st.Pool().Exec(ctx, `alter table plan_tasks drop column does_not_merge`)
	must(t, err)
	_, err = st.Migrate(ctx)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		for _, generation := range []uint64{1, 2} {
			got := readPlan(t, tx, planIssue, generation)
			if merges := got.MergingTasks(); !slices.Equal(merges, []string{"delivery"}) {
				t.Errorf("upgraded plan generation %d merges %v, want its existing delivery alone", generation, merges)
			}
		}
	})
}

func TestAnExplicitMergeOptOutSurvivesAnImageRollbackAndPlanCarry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const version = 20261224173145
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: 1, Task: "delivery", PlanVersion: 1, State: TaskWaiting},
			{Issue: planIssue, Generation: 1, Task: "inspection", PlanVersion: 1, State: TaskWaiting, DoesNotMerge: true},
		}, nil)
	})
	down, err := migrations.WayBack(version)
	must(t, err)
	_, err = st.Pool().Exec(ctx, down)
	must(t, err)
	_, err = st.Migrate(ctx)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, generation := range []uint64{1, 2, 3} {
			p := readPlan(t, tx, planIssue, generation)
			if !p.TaskMerges("delivery") || p.TaskMerges("inspection") {
				t.Fatalf("generation %d merges %v, want delivery without inspection", generation, p.MergingTasks())
			}
		}
	})
	_, err = st.Pool().Exec(ctx, down)
	must(t, err)
	_, err = st.Pool().Exec(ctx, `alter table plan_tasks drop column does_not_merge`)
	must(t, err)
	_, err = st.Migrate(ctx)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: 4, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: 4, Task: "delivery", PlanVersion: 1, State: TaskWaiting},
			{Issue: planIssue, Generation: 4, Task: "inspection", PlanVersion: 1, State: TaskWaiting, DoesNotMerge: true},
		}, nil)
		p := readPlan(t, tx, planIssue, 4)
		if !p.TaskMerges("delivery") || p.TaskMerges("inspection") {
			t.Fatalf("plan after the table's merge option was recreated merges %v, want only delivery", p.MergingTasks())
		}
	})
}
