package record_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// storedOf is what Plan reads for the rows ownersPlan writes, which define no role.
func storedOf(v PlanVersion, tasks []PlanTask, steps []PlanStep) *StoredPlan {
	plan := &StoredPlan{Version: v, Tasks: tasks, Steps: map[string][]PlanStep{}, Roles: []PlanRole{}}
	for _, step := range steps {
		plan.Steps[step.Task] = append(plan.Steps[step.Task], step)
	}
	return plan
}

// removedTask supplies the store-read identity of a task removed after its read.
func removedTask(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) TaskID {
	t.Helper()
	_, err := tx.Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		values ($1, $2, $3, (select max(version) from issue_plans where issue = $1 and generation = $2), $3, 'waiting')`,
		issue, int64(generation), task)
	must(t, err)
	id := taskOf(t, tx, issue, generation, task).ID
	must(t, NewStore().DeleteTasks(t.Context(), tx, issue, generation, []string{task}))
	return id
}

// The plan of an issue is four tables keyed by the issue and its generation, the roles a version
// defines among them (plan_roles): one task and its two
// steps read back as they were written, every column of each, and the generation beside it reads
// no plan at all. A plan given before the daemon records its issue is written at generation 0, and
// no row of the issues table is needed for it: the plan names an issue the daemon has not recorded.
// The reviewer's step runs together with the implementer's (PlanStep.Together), a join
// plan.Supported refuses, which the record stores as it stores any step: it judges no plan. Plan
// and PlansOf each read that mark back.
func TestPlanRowsRoundTrip(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	v, tasks, steps := ownersPlan(planIssue, issue.Generation, 4, planOwner, planGivenAt)
	tasks[0].State, tasks[0].StoppedReason = TaskStopped, "task a of LEGION-208 was stopped by its owner"
	tasks[0].Place = TaskPlace{Kind: PlaceStep, Position: 2}
	tasks[0].Counts = ReturnCounts{Pass: 3, BackwardMoves: map[string]int{"reviewing-implementing": 2}}
	steps[1].Together = true
	early, earlyTasks, earlySteps := ownersPlan(unrecorded, 0, 1, otherOwner, planGivenAt.Add(time.Hour))

	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, NewStore(), issue))
		putPlan(t, tx, v, tasks, steps)
		putPlan(t, tx, early, earlyTasks, earlySteps)
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := readPlan(t, tx, planIssue, issue.Generation), storedOf(v, tasks, steps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of %s = %#v, want %#v", planIssue, got, want)
		}
		if got := readPlan(t, tx, planIssue, issue.Generation+1); got != nil {
			t.Fatalf("the plan of %s at the next generation = %#v, want none: no plan was given there", planIssue, got)
		}
		if got, want := readPlan(t, tx, unrecorded, 0), storedOf(early, earlyTasks, earlySteps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of unrecorded %s at generation 0 = %#v, want %#v", unrecorded, got, want)
		}
		plans, err := NewStore().PlansOf(ctx, tx, []string{planIssue})
		must(t, err)
		if got := plans[planIssue]; got == nil || len(got.Steps["a"]) != 2 || !got.Steps["a"][1].Together {
			t.Fatalf("PlansOf reads the plan of %s as %#v, want task a's step 2 joined to the step before it", planIssue, got)
		}
		recorded, err := NewStore().Issue(ctx, tx, unrecorded)
		must(t, err)
		if recorded != nil {
			t.Fatalf("%s is recorded as %#v, want no record: the fixture must hold a plan of an issue the daemon has not recorded", unrecorded, recorded)
		}
	})
}

// INFRA-6532, a contract the progress proof reads of a version: a task a version adds holds no joined
// head and no joined inputs. Only a join writes them, together (SetJoinedHeads), and the version's
// write of a task writes neither, whatever the version's task carries (PutPlan's insert): a new task
// reads both empty, and a task the version keeps keeps the join it held. c is given with a stale join
// of its own, which the write leaves out.
func TestAVersionsNewTaskHoldsNoJoin(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v1, tasks1, steps1 := ownersPlan(planIssue, 3, 1, planOwner, planGivenAt)
	v2, tasks2, steps2 := ownersPlan(planIssue, 3, 2, planOwner, planGivenAt.Add(time.Hour))
	tasks2 = append(tasks2, PlanTask{Issue: planIssue, Generation: 3, Task: "c", PlanVersion: 2, BlockText: "Check the widget.",
		Needs: []string{"a"}, State: TaskWaiting, JoinedHead: "stale-head", JoinedInputs: map[string]string{"a": "stale"}})
	steps2 = append(steps2, PlanStep{Issue: planIssue, Generation: 3, Task: "c", Position: 1, Role: "reviewer", Type: "review"})
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v1, tasks1, steps1)
		must(t, NewStore().SetJoinedHeads(ctx, tx, planIssue, 3, "a", "head-a", map[string]string{"b": "head-b"}))
		putPlan(t, tx, v2, tasks2, steps2)
		added := taskOf(t, tx, planIssue, 3, "c")
		if added.JoinedHead != "" || len(added.JoinedInputs) != 0 {
			t.Errorf("task c, which version 2 adds, holds joined head %q and joined inputs %v; want neither: only a join writes them",
				added.JoinedHead, added.JoinedInputs)
		}
		// Control: the reading sees a join where one is held: task a, which version 2 keeps, keeps its own.
		kept := taskOf(t, tx, planIssue, 3, "a")
		if kept.JoinedHead != "head-a" || kept.JoinedInputs["b"] != "head-b" {
			t.Errorf("task a, which version 2 keeps, holds joined head %q and joined inputs %v; want head-a and b at head-b",
				kept.JoinedHead, kept.JoinedInputs)
		}
	})
}

// runRows is the number of rows of step_starts, the runs, of task of issue at generation: every run
// the Lean copy's loader reads under a task of that id (corerun/workflowcore's runOf reads a run of
// the issue's generation under the plan task of its id).
func runRows(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) int {
	t.Helper()
	var n int
	if err := tx.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task).Scan(&n); err != nil {
		t.Fatalf("read the runs of task %s of %s at generation %d: %v", task, issue, generation, err)
	}
	return n
}

// unstartedWithRuns is each task of the plan of issue at generation that stands where a version
// writes a task it adds or keeps unstarted, waiting at no act (PutPlan), and has a run, with the
// number of its runs: the Lean copy reads such a task as unstarted (corerun/workflowcore's state).
func unstartedWithRuns(t *testing.T, tx pgx.Tx, issue string, generation uint64) map[string]int {
	t.Helper()
	found := map[string]int{}
	for _, task := range readPlan(t, tx, issue, generation).Tasks {
		if task.State != TaskWaiting || task.Place.Started() {
			continue
		}
		if n := runRows(t, tx, issue, generation, task.Task); n > 0 {
			found[task.Task] = n
		}
	}
	return found
}

// INFRA-6532, a contract the progress proof reads of a version: a task a version adds under a new id
// has no run, and a version never removes a task that runs. A run is written only by the start of a
// stored task (StartRun, insertRun), a version's write of a task writes none (PutPlan), and a version
// removes only a waiting or a stopped task (DeleteTasks). Task a runs its first step; version 2
// removes w, which never started, and adds c: c, which version 2 adds, has no run, and a version that
// would remove a is refused. Version 3 gives a, c and w: no task that waits at no act, w, which
// version 3 adds back, among them, has a run. A task that ran and then stood stopped, or waiting at no
// act after a stop, keeps its ended runs when a version removes it, and a later version that gives its
// id again adds a task with those runs (corerun/workflowcore's
// TestATaskAVersionAddsBackLoadsTheRunsOfTheTaskItRemoved holds that state).
func TestAVersionsNewTaskHasNoRun(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	const generation = 3
	// version is ownersPlan's version, task a, with a review task of each of ids beside it.
	version := func(n int, at time.Time, ids ...string) (PlanVersion, []PlanTask, []PlanStep) {
		v, tasks, steps := ownersPlan(planIssue, generation, n, planOwner, at)
		for _, id := range ids {
			tasks = append(tasks, PlanTask{Issue: planIssue, Generation: generation, Task: id, PlanVersion: n, BlockText: "Review " + id + ".",
				Needs: []string{"a"}, State: TaskWaiting})
			steps = append(steps, PlanStep{Issue: planIssue, Generation: generation, Task: id, Position: 1, Role: "reviewer", Type: "review"})
		}
		return v, tasks, steps
	}
	v1, tasks1, steps1 := version(1, planGivenAt, "w")
	v2, tasks2, steps2 := version(2, planGivenAt.Add(time.Hour), "c")
	v3, tasks3, steps3 := version(3, planGivenAt.Add(2*time.Hour), "c", "w")
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v1, tasks1, steps1)
		a := taskOf(t, tx, planIssue, generation, "a").ID
		first := TaskPlace{Kind: PlaceStep, Position: 1}
		must(t, NewStore().MoveTask(ctx, tx, a, first, TaskRunning))
		at := planGivenAt.Add(time.Minute)
		_, err := startTestRun(ctx, tx, a, first, "legion-legion-legion-208-implementer", "implementer", RunEntry{}, at)
		must(t, err)

		must(t, NewStore().DeleteTasks(ctx, tx, planIssue, generation, []string{"w"}))
		putPlan(t, tx, v2, tasks2, steps2)
		if got := runRows(t, tx, planIssue, generation, "c"); got != 0 {
			t.Errorf("task c, which version 2 adds, has %d runs; want none: only a start of a stored task writes a run", got)
		}
		// Control: the reading counts a run where one is held: task a, which version 2 keeps, ran its first step.
		if got := runRows(t, tx, planIssue, generation, "a"); got != 1 {
			t.Errorf("control: task a, which ran its first step, has %d runs; want 1", got)
		}

		// A version that would remove a, which runs, is refused, so no later version adds a task under a's id.
		if err := NewStore().DeleteTasks(ctx, tx, planIssue, generation, []string{"a"}); err == nil || !strings.Contains(err.Error(), "no waiting or stopped task [a]") {
			t.Errorf("a version's removal of task a, which runs = %v; want it refused as no waiting or stopped task: a later version would add a task under the id of a's runs", err)
		}
		putPlan(t, tx, v3, tasks3, steps3)
		// The reading enumerates a task that waits at no act: w, which version 3 adds back.
		if w := taskOf(t, tx, planIssue, generation, "w"); w.State != TaskWaiting || w.Place.Started() {
			t.Fatalf("UNKNOWN: task w after version 3 = %s at %+v; want it waiting at no act, a task the reading counts", w.State, w.Place)
		}
		if got := unstartedWithRuns(t, tx, planIssue, generation); len(got) != 0 {
			t.Errorf("after version 3, the tasks that wait at no act and have runs = %v; want none: a task a version adds or keeps unstarted has no run", got)
		}
	})
}

// A later version is the plan in force: Plan reads the highest version, the tasks it gives are
// written over the tasks of the same id, and their steps are the steps it gives, so a step the
// later version leaves out is gone. The same version given twice is refused, and so is a step of a
// task the version does not give, whose steps the write would otherwise leave beside the task.
func TestALaterVersionIsThePlanInForceAndItsTasksAreItsOwn(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v1, tasks1, steps1 := ownersPlan(planIssue, 3, 1, planOwner, planGivenAt)
	v2, tasks2, steps2 := ownersPlan(planIssue, 3, 2, planOwner, planGivenAt.Add(time.Hour))
	tasks2[0].BlockText = "Build the widget, then its gadget."
	steps2 = steps2[:1]

	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v1, tasks1, steps1)
		putPlan(t, tx, v2, tasks2, steps2)
		if got, want := readPlan(t, tx, planIssue, 3), storedOf(v2, tasks2, steps2); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan after version 2 = %#v, want version 2's task and its one step: %#v", got, want)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if err := NewStore().PutPlan(ctx, tx, v2, tasks2, steps2); err == nil {
			t.Fatalf("version 2 given a second time was stored, want it refused")
		}
	})
	v3, tasks3, steps3 := ownersPlan(planIssue, 3, 3, planOwner, planGivenAt.Add(2*time.Hour))
	steps3[1].Task = "b"
	inTx(t, st, func(tx pgx.Tx) {
		if err := NewStore().PutPlan(ctx, tx, v3, tasks3, steps3); err == nil || !strings.Contains(err.Error(), "task b") {
			t.Fatalf("a step of a task version 3 does not give = %v, want it refused naming the task", err)
		}
	})
}

// A plan step of role architect is refused before anything is written, naming its task and its
// place: the record's SQL reads the role architect as accepting (the owner's acceptance run), where
// plan.RunsAs reads it as step, so such a row would stand at another phase in SQL than in Go. The
// table's own check takes the word (plan_steps_role_check holds a role to its grammar alone).
//
// Its control is PutPlan without the refusal, which stores the version and fails the first
// assertion.
func TestAPlanStepOfTheArchitectIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 3, 1, planOwner, planGivenAt)
	steps[1].Role = string(claim.RoleArchitect)
	inTx(t, st, func(tx pgx.Tx) {
		err := NewStore().PutPlan(ctx, tx, v, tasks, steps)
		if err == nil || !strings.Contains(err.Error(), "step 2 of task a") || !strings.Contains(err.Error(), string(claim.RoleArchitect)) {
			t.Fatalf("a plan whose step 2 of task a is the architect's = %v, want it refused naming the task, the step and the role", err)
		}
		if got := readPlan(t, tx, planIssue, 3); got != nil {
			t.Fatalf("the plan of %s after the refusal = %#v, want none", planIssue, got)
		}
		var rows int
		must(t, tx.QueryRow(ctx, `select count(*) from plan_steps where issue = $1 and generation = 3`, planIssue).Scan(&rows))
		if rows != 0 {
			t.Fatalf("plan_steps holds %d rows of %s at generation 3 after the refusal, want none", rows, planIssue)
		}
	})
}

// A phases row carries the step its role runs, the task and the step's place in it, which enter
// writes for an issue with plan rows (record.PhaseRow.StepTask and StepPlace). A row written with
// neither, which is the row of every issue with no plan rows, reads no task and place 0.
func TestAPhaseRowCarriesItsStep(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	reviewer := PhaseRow{Issue: planIssue, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", StepTask: "a", StepPlace: 2}
	implementer := PhaseRow{Issue: planIssue, Role: claim.RoleImplementer, Claim: "legion-legion-legion-208-implementer"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, NewStore(), issueFixture(planIssue)))
		must(t, NewStore().PutPhase(ctx, tx, reviewer))
		must(t, NewStore().PutPhase(ctx, tx, implementer))
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		if got := recordtest.RowNow(rows, nil, planIssue, claim.RoleReviewer); got.StepTask != "a" || got.StepPlace != 2 {
			t.Fatalf("the reviewer's row runs step %d of task %q, want step 2 of task a as it was written", got.StepPlace, got.StepTask)
		}
		if got := recordtest.RowNow(rows, nil, planIssue, claim.RoleImplementer); got.StepTask != "" || got.StepPlace != 0 {
			t.Fatalf("the implementer's row runs step %d of task %q, want no step: it was written with none", got.StepPlace, got.StepTask)
		}
	})
}

// The step a phases row runs is a step of one generation's plan, whose task ids the next
// generation's plan need not share, so a new generation clears it with the entry's task: the row
// reads no step until the new generation's own start of the role writes one. The role's entry
// stays on the run whose start raised it, as ClearGeneration keeps every entry, and the clear
// empties that entry's task there (RunEntry.Task). The row reads its step before the clear, which
// is the control: a store that never kept the step would read none after it too.
func TestANewGenerationClearsTheStepOfAPhaseRow(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	row := PhaseRow{Issue: planIssue, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", StepTask: "a", StepPlace: 2}
	// entry is the reviewer's entry now: the run of a's step 2, the reviewer's, whose start
	// raised it.
	entry := func(tx pgx.Tx) RunEntry {
		t.Helper()
		runs, err := NewStore().EntryRuns(ctx, tx, []string{planIssue})
		must(t, err)
		run, ran := RoleEntryRun(runs, planIssue, claim.RoleReviewer)
		if !ran || run.Ref.Task().String() != "a" || run.Ref.Position() != 2 {
			t.Fatalf("the reviewer's entry stands on run %+v (%t), want the run of a's step 2 the fixture started", run.Ref, ran)
		}
		return run.Entry
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, NewStore(), issue))
		v, tasks, steps := ownersPlan(planIssue, issue.Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().PutPhase(ctx, tx, row))
		seedEntry(t, tx, planIssue, claim.RoleReviewer, RunEntry{Entry: 2, Task: "Review it."}, planGivenAt)
		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		if got := recordtest.RowNow(rows, nil, planIssue, claim.RoleReviewer); got.StepTask != "a" || got.StepPlace != 2 {
			t.Fatalf("the reviewer's row before the new generation runs step %d of task %q, want step 2 of task a as it was written", got.StepPlace, got.StepTask)
		}
		if got := entry(tx); got.Entry != 2 || got.Task != "Review it." {
			t.Fatalf("the reviewer's entry before the new generation = %+v, want entry 2 carrying its task as it was raised", got)
		}
		// The clear is required to be handed a forget (KeptForget), which runs here over no
		// decision and no queued request: the issue keeps and queues none.
		_, err = NewStore().ClearGeneration(ctx, tx, issue, forgetNothing)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := entry(tx); got.Entry != 2 || got.Task != "" {
			t.Fatalf("the reviewer's entry after a new generation = %+v, want 2 kept and its task cleared", got)
		}
		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		got := recordtest.RowNow(rows, nil, planIssue, claim.RoleReviewer)
		if got.Role != claim.RoleReviewer || got.Claim != row.Claim {
			t.Fatalf("the reviewer's row after a new generation = %+v, want the row the fixture wrote, kept", got)
		}
		if got.StepTask != "" || got.StepPlace != 0 {
			t.Fatalf("the reviewer's row after a new generation runs step %d of task %q, want none", got.StepPlace, got.StepTask)
		}
	})
}

// A run of a child again, a person's todo on it and a re-admission of a root start the owner's plan
// from its start (CarryPlan with carried false): the new generation holds the same versions and
// the same steps, each task waiting at no act with every count 0; the old generation's rows stay
// as they were. The count of starts of each place is not the plan's: it lives in step_starts alone
// (record.StepPlace), which the copy does not touch.
func TestARerunCopiesTheOwnersPlanFresh(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	tasks[0].Task, steps[0].Task, steps[1].Task = "c", "c", "c"
	tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
	tasks[0].Counts = ReturnCounts{Pass: 2, BackwardMoves: map[string]int{"reviewing-implementing": 1}}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, NewStore(), issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, false))
	})

	fresh := v
	fresh.Generation = 2
	freshTask := tasks[0]
	freshTask.Generation, freshTask.State, freshTask.Place = 2, TaskWaiting, TaskPlace{}
	freshTask.Counts = ReturnCounts{}
	var freshSteps []PlanStep
	for _, step := range steps {
		step.Generation = 2
		freshSteps = append(freshSteps, step)
	}
	inTx(t, st, func(tx pgx.Tx) {
		freshTask.ID = taskOf(t, tx, planIssue, 2, "c").ID
		if got, want := readPlan(t, tx, planIssue, 2), storedOf(fresh, []PlanTask{freshTask}, freshSteps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of the new generation = %#v, want the owner's plan from its start: %#v", got, want)
		}
		if got, want := readPlan(t, tx, planIssue, 1), storedOf(v, tasks, steps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of the old generation after the copy = %#v, want it as it was: %#v", got, want)
		}
	})
}

// A hand-over that carries its orphan's run (CarryPlan with carried true) carries where each task
// stands: its state, its place and its counts, so the orphan goes on at the step it stood at. An
// issue that ran before the release has no plan rows, and the carry writes none for it: it goes on
// as today.
func TestACarriedPlanKeepsWhereEachTaskStands(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
	tasks[0].Counts = ReturnCounts{Pass: 2, BackwardMoves: map[string]int{"reviewing-implementing": 1}}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, "LEGION-OLD", 1, 2, true))
	})
	carried := v
	carried.Generation = 2
	carriedTask := tasks[0]
	carriedTask.Generation = 2
	var carriedSteps []PlanStep
	for _, step := range steps {
		step.Generation = 2
		carriedSteps = append(carriedSteps, step)
	}
	inTx(t, st, func(tx pgx.Tx) {
		carriedTask.ID = taskOf(t, tx, planIssue, 2, "a").ID
		if got, want := readPlan(t, tx, planIssue, 2), storedOf(carried, []PlanTask{carriedTask}, carriedSteps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the carried plan = %#v, want every task where it stood: %#v", got, want)
		}
		if got := readPlan(t, tx, "LEGION-OLD", 2); got != nil {
			t.Fatalf("the carry of an issue with no plan rows wrote %#v, want nothing", got)
		}
	})
}

// The owners' newest plan is the newest plan in force that an owner of the issue gave, in any
// generation, the generation 0 of a plan given before the daemon recorded the issue among them.
// An owner is an architect of the issue's tree now (ArchitectOfTree): a plan another tree's
// architect gave is not an owner's, however new, until that architect's issue is a member of the
// tree, and neither is a plan of the default steps, which nobody gave. An issue of a tree whose
// architects gave none has none.
func TestOwnersNewestPlanReadsOnlyAnOwnersGift(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	given, givenTasks, givenSteps := ownersPlan(planIssue, 0, 3, planOwner, planGivenAt)
	another, anotherTasks, anotherSteps := ownersPlan(planIssue, 1, 5, otherOwner, planGivenAt.Add(time.Hour))
	defaults := PlanVersion{Issue: planIssue, Generation: 2, Version: 0, Source: PlanSourceDefault, GivenAt: planGivenAt.Add(2 * time.Hour)}
	defaultTasks := []PlanTask{{Issue: planIssue, Generation: 2, Task: "default", BlockText: "The project's default steps.", State: TaskWaiting}}
	defaultSteps := []PlanStep{{Issue: planIssue, Generation: 2, Task: "default", Position: 1, Role: planStepOne, Type: "implementation"}}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, given, givenTasks, givenSteps)
		putPlan(t, tx, another, anotherTasks, anotherSteps)
		putPlan(t, tx, defaults, defaultTasks, defaultSteps)
	})
	newest := func(t *testing.T, issue Issue) *StoredPlan {
		t.Helper()
		var got *StoredPlan
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = OwnersNewestPlan(ctx, NewStore(), tx, issue)
			must(t, err)
		})
		return got
	}

	if got, want := newest(t, issue), storedOf(given, givenTasks, givenSteps); !reflect.DeepEqual(got, want) {
		t.Fatalf("the owners' newest plan = %#v, want the one the root's architect gave at generation 0: %#v", got, want)
	}
	member := issueFixture("LEGION-300")
	member.Tree = planIssue
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, NewStore(), member)) })
	if got, want := newest(t, issue), storedOf(another, anotherTasks, anotherSteps); !reflect.DeepEqual(got, want) {
		t.Fatalf("the owners' newest plan with LEGION-300 a member = %#v, want the one its sub-architect gave at generation 1: %#v", got, want)
	}
	elsewhere := issue
	elsewhere.Tree = "LEGION-400"
	if got := newest(t, elsewhere); got != nil {
		t.Fatalf("the owners' newest plan of %s in tree LEGION-400 = %#v, want none: no architect of that tree gave one", planIssue, got)
	}
}

// An architect of an issue's tree now is the architect of the tree's root, or of a member the
// record holds in that tree, a sub-architect: the one rule of who owns an issue, which an
// architect's call on a recorded issue and the giver of a plan at the issue's first step are both
// held to. The architect of another tree is not, nor the architect of an issue that stood in the
// tree and now stands in a tree of its own, nor a claim that is no architect's.
func TestArchitectOfTreeIsTheRootsOrAMembersArchitect(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	member, moved, issue := issueFixture("LEGION-209"), issueFixture("LEGION-210"), issueFixture("LEGION-211")
	member.Tree, issue.Tree = planIssue, planIssue
	inTx(t, st, func(tx pgx.Tx) {
		for _, recorded := range []Issue{issueFixture(planIssue), member, moved, issue} {
			must(t, recordtest.WriteIssue(ctx, tx, NewStore(), recorded))
		}
		for architect, want := range map[claim.Token]bool{
			planOwner:                              true,
			"legion-legion-legion-209-architect":   true,
			"legion-legion-legion-210-architect":   false,
			otherOwner:                             false,
			"legion-legion-legion-208-implementer": false,
			"":                                     false,
		} {
			got, err := ArchitectOfTree(ctx, NewStore(), tx, architect, issue)
			must(t, err)
			if got != want {
				t.Errorf("ArchitectOfTree(%q, LEGION-211 of the tree %s) = %t, want %t", architect, planIssue, got, want)
			}
		}
	})
}

// The plans of earlier owners a first step passes over are each plan of the issue in force whose
// giver is no architect of the issue's tree now (ArchitectOfTree), with its version and its giver,
// in the order they were given: a plan of the tree root's architect is not among them, nor a plan
// of a sub-architect, nor a plan of the default steps, which nobody gave. Once the issue stands in
// a tree of its own, each of those owners' plans is an earlier owner's. (A first step in a group
// that takes no plan passes its owner's plans over too, which workflow's passOverOwners reads.)
func TestPlansOfEarlierOwnersLeaveOutEachArchitectOfTheTree(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	const key = "LEGION-210"
	member, issue := issueFixture("LEGION-209"), issueFixture(key)
	member.Tree, issue.Tree = planIssue, planIssue
	earlier, earlierTasks, earlierSteps := ownersPlan(key, 0, 2, otherOwner, planGivenAt)
	bySub, bySubTasks, bySubSteps := ownersPlan(key, 1, 3, "legion-legion-legion-209-architect", planGivenAt.Add(time.Hour))
	own, ownTasks, ownSteps := ownersPlan(key, 2, 4, planOwner, planGivenAt.Add(2*time.Hour))
	defaults := PlanVersion{Issue: key, Generation: 3, Version: 0, Source: PlanSourceDefault, GivenAt: planGivenAt.Add(3 * time.Hour)}
	defaultTasks := []PlanTask{{Issue: key, Generation: 3, Task: "default", BlockText: "The project's default steps.", State: TaskWaiting}}
	inTx(t, st, func(tx pgx.Tx) {
		for _, recorded := range []Issue{issueFixture(planIssue), member, issue} {
			must(t, recordtest.WriteIssue(ctx, tx, NewStore(), recorded))
		}
		putPlan(t, tx, earlier, earlierTasks, earlierSteps)
		putPlan(t, tx, bySub, bySubTasks, bySubSteps)
		putPlan(t, tx, own, ownTasks, ownSteps)
		putPlan(t, tx, defaults, defaultTasks, nil)
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := PlansOfEarlierOwners(ctx, NewStore(), tx, issue)
		must(t, err)
		if want := []PlanVersion{earlier}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the plans of earlier owners of %s in the tree %s = %#v, want the other tree's alone: %#v", key, planIssue, got, want)
		}
		alone := issue
		alone.Tree = key
		got, err = PlansOfEarlierOwners(ctx, NewStore(), tx, alone)
		must(t, err)
		if want := []PlanVersion{earlier, bySub, own}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the plans of earlier owners of %s in a tree of its own = %#v, want every owner's: %#v", key, got, want)
		}
	})
}

// DeletePlan deletes one plan, every row of its generation in each of its four tables, and leaves
// the plan of each other generation as it was.
func TestDeletePlanRemovesEachOfItsTables(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	gone, goneTasks, goneSteps := ownersPlan(planIssue, 0, 2, otherOwner, planGivenAt)
	later, laterTasks, laterSteps := ownersPlan(planIssue, 0, 3, otherOwner, planGivenAt.Add(time.Minute))
	kept, keptTasks, keptSteps := ownersPlan(planIssue, 1, 3, planOwner, planGivenAt.Add(time.Hour))
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, gone, goneTasks, goneSteps)
		putPlan(t, tx, later, laterTasks, laterSteps)
		must(t, NewStore().PutPlanRoles(ctx, tx, planIssue, 0, 3, []PlanRole{planRole(planIssue, 0, 3, "prober")}))
		putPlan(t, tx, kept, keptTasks, keptSteps)
		must(t, NewStore().DeletePlan(ctx, tx, planIssue, 0))
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, table := range []string{"issue_plans", "plan_tasks", "plan_steps", "plan_roles"} {
			var left int
			must(t, tx.QueryRow(ctx, "select count(*) from "+table+" where issue = $1 and generation = 0", planIssue).Scan(&left))
			if left != 0 {
				t.Fatalf("%s holds %d rows of the deleted plan, want none", table, left)
			}
		}
		if got, want := readPlan(t, tx, planIssue, 1), storedOf(kept, keptTasks, keptSteps); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of generation 1 after the delete of generation 0's = %#v, want it as it was: %#v", got, want)
		}
	})
}

// planRole is the role name of the plan of issue at generation, as version defines it: a type, a
// model and a prompt, every field written, so a round trip that drops a column can fail.
func planRole(issue string, generation uint64, version int, name string) PlanRole {
	return PlanRole{
		Issue: issue, Generation: generation, Role: name, PlanVersion: version,
		Type: "testing", Model: "listed-model", Prompt: "# " + name + "\n\nProbe the change.\n",
	}
}

// The roles a plan defines are stored with the version that wrote them, read with the plan, and
// carried with it to a new generation. A later version's roles replace the earlier version's, so a
// role the later version drops is gone, and a version that defines none leaves the plan with none,
// read as an empty list. A launch reads one role at the issue's current generation (PlanRoleOf):
// a role the plan defines is found with its model and its prompt, and one it does not define is no
// error. A role of another issue, generation or version is refused before anything is written.
func TestAPlansRolesAreStoredReadAndCarried(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture(planIssue)
	at := issue.Generation
	v1, tasks1, steps1 := ownersPlan(planIssue, at, 1, planOwner, planGivenAt)
	v2, tasks2, steps2 := ownersPlan(planIssue, at, 2, planOwner, planGivenAt.Add(time.Hour))
	prober, critic := planRole(planIssue, at, 1, "prober"), planRole(planIssue, at, 2, "critic")
	roles := func(tx pgx.Tx, issue string, generation uint64) []PlanRole {
		t.Helper()
		plan := readPlan(t, tx, issue, generation)
		if plan == nil {
			t.Fatalf("the plan of %s at generation %d reads none", issue, generation)
		}
		return plan.Roles
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		putPlan(t, tx, v1, tasks1, steps1)
		must(t, records.PutPlanRoles(ctx, tx, planIssue, at, 1, []PlanRole{prober}))
		if got := roles(tx, planIssue, at); !reflect.DeepEqual(got, []PlanRole{prober}) {
			t.Fatalf("the roles of version 1 = %#v, want prober alone", got)
		}
		putPlan(t, tx, v2, tasks2, steps2)
		must(t, records.PutPlanRoles(ctx, tx, planIssue, at, 2, []PlanRole{critic}))
		if got := roles(tx, planIssue, at); !reflect.DeepEqual(got, []PlanRole{critic}) {
			t.Fatalf("the roles of version 2 = %#v, want critic alone: version 2 dropped prober", got)
		}
		must(t, records.PutPlanRoles(ctx, tx, planIssue, at, 2, nil))
		if got := roles(tx, planIssue, at); got == nil || len(got) != 0 {
			t.Fatalf("the roles of a version that defines none = %#v, want an empty list", got)
		}
		must(t, records.PutPlanRoles(ctx, tx, planIssue, at, 2, []PlanRole{critic}))
	})
	for _, wrong := range []PlanRole{
		planRole("LEGION-209", at, 2, "critic"),
		planRole(planIssue, at+1, 2, "critic"),
		planRole(planIssue, at, 1, "critic"),
	} {
		inTx(t, st, func(tx pgx.Tx) {
			if err := records.PutPlanRoles(ctx, tx, planIssue, at, 2, []PlanRole{wrong}); err == nil || !strings.Contains(err.Error(), "critic") {
				t.Fatalf("a role of %s at generation %d and version %d put as version 2 of %s at generation %d = %v, want it refused naming it",
					wrong.Issue, wrong.Generation, wrong.PlanVersion, planIssue, at, err)
			}
			if got := roles(tx, planIssue, at); !reflect.DeepEqual(got, []PlanRole{critic}) {
				t.Fatalf("the roles after a refused put = %#v, want critic as it was", got)
			}
		})
	}

	// A fresh issue whose plan at generation 1 defines critic: the copy to generation 2 holds it.
	const fresh = "LEGION-209"
	fv, ftasks, fsteps := ownersPlan(fresh, 1, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, fv, ftasks, fsteps)
		must(t, records.PutPlanRoles(ctx, tx, fresh, 1, 1, []PlanRole{planRole(fresh, 1, 1, "critic")}))
		must(t, records.CarryPlan(ctx, tx, fresh, 1, 2, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := roles(tx, fresh, 2), []PlanRole{planRole(fresh, 2, 1, "critic")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the roles of the carried plan = %#v, want %#v", got, want)
		}
		if got, want := roles(tx, fresh, 1), []PlanRole{planRole(fresh, 1, 1, "critic")}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the roles of the old generation after the copy = %#v, want them as they were: %#v", got, want)
		}

		got, found, err := records.PlanRoleOf(ctx, tx, planIssue, "critic")
		must(t, err)
		if !found || !reflect.DeepEqual(got, critic) {
			t.Fatalf("PlanRoleOf(%s, critic) = %#v, %t; want %#v", planIssue, got, found, critic)
		}
		ghost, found, err := records.PlanRoleOf(ctx, tx, planIssue, "ghost")
		if err != nil || found || ghost != (PlanRole{}) {
			t.Fatalf("PlanRoleOf(%s, ghost) = %#v, %t, %v; want no role and no error", planIssue, ghost, found, err)
		}
	})
}

// DeleteTasks deletes each task it names with its steps, the act of a later version that removes a
// waiting or a stopped task, and leaves the plan's version and every other task as they were.
func TestDeleteTasksRemovesTheirStepsAndLeavesTheRest(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	b := tasks[0]
	b.Task, b.Needs, b.Merges = "b", nil, false
	bStep := PlanStep{Issue: planIssue, Generation: 1, Task: "b", Position: 1, Role: planStepOne, Type: "implementation"}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, append(tasks, b), append(steps, bStep))
		b.ID = taskOf(t, tx, planIssue, 1, "b").ID
		must(t, NewStore().DeleteTasks(ctx, tx, planIssue, 1, []string{"a"}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := readPlan(t, tx, planIssue, 1), storedOf(v, []PlanTask{b}, []PlanStep{bStep}); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan after task a was deleted = %#v, want task b and its step alone: %#v", got, want)
		}
	})
}

// A carry writes the task a return carries a reported defect for, and every other carry writes no
// task over whatever an earlier carry left; only a reported defect a change carries names a task.
// DeleteTasks gives back the carry of each open reported defect its generation carries for a task it
// removes: carried_by and the task are cleared, so the defect is a reason again. It gives back no
// other task's carry, no carry that names no task (a next change's, a check's), and no carry of
// another generation.
func TestDeleteTasksGivesBackOnlyTheCarriesOfTheTasksItRemoves(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	b := tasks[0]
	b.Task, b.Needs, b.Merges = "b", nil, false
	bStep := PlanStep{Issue: planIssue, Generation: 1, Task: "b", Position: 1, Role: planStepOne, Type: "implementation"}
	head := strings.Repeat("a", 40)
	reported := func(text string) Defect {
		return Defect{Issue: planIssue, Generation: 1, Kind: DefectKindDefect, Text: text, Role: claim.RoleMerger, Head: head, ReportedAt: planGivenAt}
	}
	ids := map[string]int64{}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(planIssue), phase.Admitted)
		putPlan(t, tx, v, append(tasks, b), append(steps, bStep))
		for _, name := range []string{"of a", "of b", "of the change", "of a, then the change", "of a at generation 2"} {
			id, err := records.PutDefect(ctx, tx, reported(name))
			must(t, err)
			ids[name] = id
		}
		check := Defect{Issue: planIssue, Generation: 1, Kind: DefectKindCheck, Text: "c-done failed", Check: "c-done", Result: "result-1",
			ReportedAt: planGivenAt, CarriedBy: 1}
		id, err := records.PutDefect(ctx, tx, check)
		must(t, err)
		ids["a check's"] = id
		must(t, records.CarryDefects(ctx, tx, planIssue, 1, "a", []int64{ids["of a"], ids["of a, then the change"]}))
		must(t, records.CarryDefects(ctx, tx, planIssue, 1, "b", []int64{ids["of b"]}))
		must(t, records.CarryDefects(ctx, tx, planIssue, 1, "", []int64{ids["of the change"], ids["of a, then the change"]}))
		must(t, records.CarryDefects(ctx, tx, planIssue, 2, "a", []int64{ids["of a at generation 2"]}))
	})
	for _, refused := range []Defect{
		{Issue: planIssue, Generation: 1, Kind: DefectKindRequest, Text: "a request", Role: claim.RoleController, ReportedAt: planGivenAt,
			CarriedBy: 1, CarriedTask: "a"},
		func() Defect { d := reported("uncarried"); d.CarriedTask = "a"; return d }(),
	} {
		inTx(t, st, func(tx pgx.Tx) {
			if _, err := records.PutDefect(ctx, tx, refused); err == nil {
				t.Fatalf("PutDefect took %+v, want it refused: only a reported defect a change carries names a task", refused)
			}
		})
	}
	carries := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		inTx(t, st, func(tx pgx.Tx) {
			open, err := records.OpenDefects(ctx, tx, planIssue)
			must(t, err)
			for name, id := range ids {
				for _, defect := range open {
					if defect.ID == id {
						got[name] = fmt.Sprintf("%d/%s", defect.CarriedBy, defect.CarriedTask)
					}
				}
			}
		})
		return got
	}
	if got, want := carries(), map[string]string{"of a": "1/a", "of b": "1/b", "of the change": "1/", "of a, then the change": "1/",
		"of a at generation 2": "2/a", "a check's": "1/"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the carries (carried_by/task) = %v, want %v: each carry writes its task, the change's none", got, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.DeleteTasks(ctx, tx, planIssue, 1, []string{"a"}))
	})
	if got, want := carries(), map[string]string{"of a": "0/", "of b": "1/b", "of the change": "1/", "of a, then the change": "1/",
		"of a at generation 2": "2/a", "a check's": "1/"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the carries after task a was removed = %v, want %v: only a's carry of generation 1 given back", got, want)
	}
}

// MoveTask writes where one task stands and its state, the place one function of the walk keeps
// (workflow's moveTask): a task at a step, at its retro or at its merge, or at no act. A move takes
// a stopped task's reason away, since the task is no longer stopped: the one move of a stopped
// task that keeps it in the workflow is its start again at step 1 (workflow's startAtFirstStep). A stop
// is StopTask's, which keeps the place and records why. A task the plan does not hold, a place no
// plan has and a stop without its reason are refused.
func TestMoveTaskAndStopTaskWriteWhereATaskStands(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
	})
	stands := func(tx pgx.Tx) PlanTask {
		t.Helper()
		plan := readPlan(t, tx, planIssue, 1)
		if plan == nil || len(plan.Tasks) != 1 {
			t.Fatalf("the plan = %#v, want its one task", plan)
		}
		return plan.Tasks[0]
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskRunning))
		if got := stands(tx); got.State != TaskRunning || got.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) {
			t.Fatalf("task a after its move = %s at %+v, want running at step 2", got.State, got.Place)
		}
		const why = "task a of LEGION-208 was stopped by its owner"
		must(t, records.StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, why))
		if got := stands(tx); got.State != TaskStopped || got.StoppedReason != why || got.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) {
			t.Fatalf("task a after its stop = %s (%q) at %+v, want stopped at step 2 with its reason", got.State, got.StoppedReason, got.Place)
		}
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		if got := stands(tx); got.State != TaskRunning || got.StoppedReason != "" || got.Place != (TaskPlace{Kind: PlaceStep, Position: 1}) {
			t.Fatalf("task a after its start again at step 1 = %s (%q) at %+v, want running at step 1 with no reason", got.State, got.StoppedReason, got.Place)
		}
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskRunning))
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceRetro}, TaskRunning))
		if got := stands(tx); got.State != TaskRunning || got.Place != (TaskPlace{Kind: PlaceRetro}) {
			t.Fatalf("task a after its move to its retro = %s at %+v, want running at its retro", got.State, got.Place)
		}
	})
	for _, tc := range []struct {
		name string
		act  func(tx pgx.Tx) error
	}{
		{"a task the plan does not hold", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, removedTask(t, tx, planIssue, 1, "z"), TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning)
		}},
		{"a step at place 0", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep}, TaskRunning)
		}},
		{"a retro at a place", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceRetro, Position: 1}, TaskRunning)
		}},
		{"a stop by a move", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskStopped)
		}},
		{"a stop without its reason", func(tx pgx.Tx) error {
			return records.StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, "")
		}},
		{"a stop of a task the plan does not hold", func(tx pgx.Tx) error {
			return records.StopTask(ctx, tx, removedTask(t, tx, planIssue, 1, "z"), "stopped")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			must(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			if err := tc.act(tx); err == nil {
				t.Fatalf("%s was written, want it refused", tc.name)
			}
		})
	}
}

// A task whose issue leaves the workflow before the task is done is left where it stands: MoveTask
// writes the state left at its place, and nothing starts it again, neither a stop (StopTask) nor a
// move to any other state, since a todo opens a new run with rows of its own. The same stop and the
// same move of the task while it still runs are written: that is the control, which shows each
// refusal is the state's and not a write the task could not take.
func TestATaskThatLeftTheWorkflowIsNeverStartedAgain(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	records := NewStore()
	step2 := TaskPlace{Kind: PlaceStep, Position: 2}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, step2, TaskRunning))
	})
	acts := []struct {
		name string
		act  func(tx pgx.Tx) error
	}{
		{"a stop", func(tx pgx.Tx) error {
			return records.StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, "stopped by its owner")
		}},
		{"a restart at its first step", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning)
		}},
		{"a move to done", func(tx pgx.Tx) error {
			return records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, step2, TaskDone)
		}},
	}
	try := func(t *testing.T, act func(tx pgx.Tx) error) error {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		return act(tx)
	}
	for _, a := range acts {
		if err := try(t, a.act); err != nil {
			t.Fatalf("control: %s of the running task = %v, want it written", a.name, err)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, step2, TaskLeft))
		if got := readPlan(t, tx, planIssue, 1).Tasks[0]; got.State != TaskLeft || got.Place != step2 {
			t.Fatalf("task a after its issue left = %s at %+v, want left at step 2", got.State, got.Place)
		}
	})
	for _, a := range acts {
		t.Run(a.name, func(t *testing.T) {
			if err := try(t, a.act); err == nil {
				t.Fatalf("%s of a task that left the workflow was written, want it refused", a.name)
			}
		})
	}
}

// A stopped task whose issue then leaves the workflow is left where it stands and keeps the
// reason it was stopped for: the state left says the run is over before the task was done, and
// the reason is the only record of why it was not done. The control is the same leave of a task
// that still runs, which had no reason and is left with none.
func TestAStoppedTaskThatLeavesTheWorkflowKeepsWhyItWasStopped(t *testing.T) {
	const why = "task a of LEGION-208 was stopped by its owner"
	step2 := TaskPlace{Kind: PlaceStep, Position: 2}
	for _, tc := range []struct {
		name    string
		stopped bool
		want    string
	}{
		{name: "a stopped task", stopped: true, want: why},
		{name: "a running task, the control", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
			records := NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				putPlan(t, tx, v, tasks, steps)
				must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, step2, TaskRunning))
				if tc.stopped {
					must(t, records.StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, why))
				}
				must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, step2, TaskLeft))
				if got := readPlan(t, tx, planIssue, 1).Tasks[0]; got.State != TaskLeft || got.StoppedReason != tc.want || got.Place != step2 {
					t.Fatalf("task a after its issue left = %s (%q) at %+v, want left at step 2 with the reason %q", got.State, got.StoppedReason, got.Place, tc.want)
				}
			})
		})
	}
}

// queryCountingTx counts each statement its caller sends, so a test can hold a read to the one
// query it promises.
type queryCountingTx struct {
	pgx.Tx
	statements int
}

func (tx *queryCountingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.statements++
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *queryCountingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.statements++
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *queryCountingTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.statements++
	return tx.Tx.Exec(ctx, sql, args...)
}

// PlanTasksOf is the task of each issue of a project at the issue's own generation, in one query
// whatever the number of issues, which the state's projection reads beside every issue it serves.
// An issue whose plan rows are of an older generation gives no row: those rows are a run that is
// over. An issue of another project gives none either. A project with no plan rows at all gives an
// empty list, in that one query too. The control is the issue whose rows are of its own
// generation, which is read whole.
func TestPlanTasksOfReadsEachIssuesTaskAtItsGenerationInOneQuery(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	current := issueFixture(planIssue)
	older := issueFixture("LEGION-209")
	elsewhere := issueFixture("OTHER-1")
	elsewhere.Project = "OTHER"
	v, tasks, steps := ownersPlan(current.Key, current.Generation, 2, planOwner, planGivenAt)
	tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
	tasks[0].Counts = ReturnCounts{Pass: 5, BackwardMoves: map[string]int{"reviewing-implementing": 3, "testing-implementing": 2}}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{current, older, elsewhere} {
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		}
		putPlan(t, tx, v, tasks, steps)
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, current.Key, current.Generation, "a").ID, tasks[0].Place, TaskRunning))
		must(t, records.PutReturnCounts(ctx, tx, current.Key, current.Generation, "a", tasks[0].Counts))
		olderV, olderTasks, olderSteps := ownersPlan(older.Key, older.Generation-1, 2, planOwner, planGivenAt)
		putPlan(t, tx, olderV, olderTasks, olderSteps)
		otherV, otherTasks, otherSteps := ownersPlan(elsewhere.Key, elsewhere.Generation, 2, planOwner, planGivenAt)
		putPlan(t, tx, otherV, otherTasks, otherSteps)
	})
	inTx(t, st, func(tx pgx.Tx) {
		counting := &queryCountingTx{Tx: tx}
		got, err := records.PlanTasksOf(ctx, counting, "LEGION")
		must(t, err)
		if !reflect.DeepEqual(got, tasks) || counting.statements != 1 {
			t.Fatalf("the plan tasks of LEGION = %+v in %d statements, want only %s's task at its generation, %+v, in one", got, counting.statements, current.Key, tasks)
		}
		counting = &queryCountingTx{Tx: tx}
		none, err := records.PlanTasksOf(ctx, counting, "NOPLANS")
		must(t, err)
		if len(none) != 0 || counting.statements != 1 {
			t.Fatalf("the plan tasks of a project with no plan rows = %+v in %d statements, want none in one", none, counting.statements)
		}
	})
}

// Where a task stands names the place a step runs at, for the count of its starts and for its
// record (record.StepPlace, the key of step_starts): the task, the kind and the place, in the words
// the count of starts already writes (workflow's placeOnWalk), so the start the walk counts for a task at
// its place is the row of step_starts that the end of that run reads, and the plan keeps no count of
// its own.
func TestATaskPlaceNamesThePlaceItsStartsAreCountedAt(t *testing.T) {
	for _, tc := range []struct {
		place TaskPlace
		want  StepPlace
	}{
		{TaskPlace{Kind: PlaceStep, Position: 2}, StepPlace{Task: "a", Kind: "step", Place: 2}},
		{TaskPlace{Kind: PlaceRetro}, StepPlace{Task: "a", Kind: "retro", Place: 0}},
		{TaskPlace{Kind: PlaceMerge}, StepPlace{Task: "a", Kind: "merge", Place: 0}},
	} {
		if got := tc.place.StepPlace("a"); got != tc.want {
			t.Errorf("task a at %+v counts its starts at %+v, want %+v", tc.place, got, tc.want)
		}
	}
}

// The counts of returns live on the task for an issue with plan rows, and on the implementer's
// phases row for an issue with none, where they lived before plans (record.PhaseRow's Pass and
// BackwardMoves): ReturnCounts and PutReturnCounts read and write the
// same place, and the write leaves every other column of that place as it was. A task the plan of
// an issue with plan rows does not hold is refused.
func TestReturnCountsLiveOnTheTaskOrOnTheImplementersRow(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	const noPlan = "LEGION-209"
	implementer := PhaseRow{Issue: noPlan, Role: claim.RoleImplementer, Claim: "legion-legion-legion-209-implementer", HandoffCommit: "abc123", Entry: 3, Pass: 1}
	counts := ReturnCounts{Pass: 4, BackwardMoves: map[string]int{"testing-implementing": 1, "reviewing-implementing": 2}}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, recordtest.WriteIssue(ctx, tx, records, issueFixture(noPlan)))
		must(t, records.PutPhase(ctx, tx, implementer))
		// The entry a release before this one raised on the implementer's row, which no write of
		// this release changes (PutPhase writes a phase worker's row none).
		_, err := tx.Exec(ctx, `update phases set entry = $3 where issue = $1 and role = $2`, noPlan, string(claim.RoleImplementer), implementer.Entry)
		must(t, err)
		must(t, records.PutReturnCounts(ctx, tx, planIssue, 1, "a", counts))
		must(t, records.PutReturnCounts(ctx, tx, noPlan, 1, "default", counts))
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []struct{ key, task string }{{planIssue, "a"}, {noPlan, "default"}} {
			got, err := records.ReturnCounts(ctx, tx, issue.key, 1, issue.task)
			if err != nil || !reflect.DeepEqual(got, counts) {
				t.Fatalf("the counts of %s = %+v, %v, want %+v", issue.key, got, err, counts)
			}
		}
		if task := readPlan(t, tx, planIssue, 1).Tasks[0]; !reflect.DeepEqual(task.Counts, counts) || task.State != TaskWaiting {
			t.Fatalf("task a after its counts were written = %+v, want the counts on it and its state kept", task)
		}
		rows, err := records.Phases(ctx, tx, planIssue)
		must(t, err)
		if len(rows) != 0 {
			t.Fatalf("the phases rows of %s, which has plan rows = %#v, want none written", planIssue, rows)
		}
		rows, err = records.Phases(ctx, tx, noPlan)
		must(t, err)
		want := implementer
		want.Pass, want.BackwardMoves = counts.Pass, counts.BackwardMoves
		if got, _ := StepRowOf(rows, claim.RoleImplementer, "", 0); !reflect.DeepEqual(got, want) {
			t.Fatalf("the implementer's row of %s = %#v, want the counts on it and every other column kept: %#v", noPlan, got, want)
		}
	})
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := records.ReturnCounts(ctx, tx, planIssue, 1, "z"); err == nil {
		t.Fatalf("the counts of a task the plan does not hold were read, want them refused")
	}
}

// A tree return preserves native defaults even when their rows match converted defaults.
// Converted started members reset on every return, but pass, roots, history and other trees do not.
func TestTreeReturnsResetOnlyConvertedPhasesOwnedCounters(t *testing.T) {
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	const native, converted, noPlan, outside = "LEGION-209", "LEGION-210", "LEGION-211", "LEGION-212"
	counts := ReturnCounts{Pass: 4, BackwardMoves: map[string]int{"reviewing-implementing": 3}}
	root := issueFixture(planIssue)
	root.Parent = nil
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		for _, key := range []string{native, converted, noPlan, outside} {
			member := issueFixture(key)
			member.Tree, member.Parent = root.Key, ParentOf(root.Key)
			at := member.Phase
			if key == noPlan {
				at = phase.Admitted
			}
			if key == outside {
				member.Tree, member.Parent = key, nil
			}
			seedAt(t, tx, member, at)
		}
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: noPlan, Role: claim.RoleImplementer}))
		putPlan(t, tx, PlanVersion{Issue: converted, Generation: 2, Source: PlanSourceDefault, GivenAt: planGivenAt},
			[]PlanTask{{Issue: converted, Generation: 2, Task: "default", BlockText: "The project's default steps.",
				StepsByDefault: true, State: TaskDone, Counts: counts}}, nil)
		_, err := tx.Exec(ctx, `update plan_tasks set legacy_phase_counts = true where issue = any($1)`,
			[]string{root.Key, converted, outside})
		must(t, err)
	})
	const untouched = `select jsonb_agg(to_jsonb(t) order by issue, generation)::text from plan_tasks t
		where issue = $1 or issue = $2 and generation = 2 or issue = $3`
	for treeReturn := 1; treeReturn <= 2; treeReturn++ {
		inTx(t, st, func(tx pgx.Tx) {
			// The root opens another generation. Members stay at generation 3 and accrue again.
			root.Generation++
			seedAt(t, tx, root, root.Phase)
			must(t, records.PutReturnCounts(ctx, tx, root.Key, root.Generation, "default", counts))
			_, err := tx.Exec(ctx, `update plan_tasks set legacy_phase_counts = true where issue = $1`, root.Key)
			must(t, err)
			for _, key := range []string{native, converted, noPlan, outside} {
				must(t, records.PutReturnCounts(ctx, tx, key, 3, "default", counts))
			}
			var equal bool
			must(t, tx.QueryRow(ctx, `select (to_jsonb(n) - 'issue' - 'branch' - 'legacy_phase_counts') =
				(to_jsonb(c) - 'issue' - 'branch' - 'legacy_phase_counts') from plan_tasks n cross join plan_tasks c
				where n.issue = $1 and n.generation = 3 and c.issue = $2 and c.generation = 3`, native, converted).Scan(&equal))
			if !equal {
				t.Fatal("native and converted current default tasks differ beyond their identity and reset provenance")
			}
			var before, after string
			must(t, tx.QueryRow(ctx, untouched, root.Key, converted, outside).Scan(&before))

			_, err = records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation-1, forgetNothing)
			must(t, err)

			must(t, tx.QueryRow(ctx, untouched, root.Key, converted, outside).Scan(&after))
			if after != before {
				t.Fatalf("tree return %d changed a root, historical or other-tree task:\n%s\nwant\n%s", treeReturn, after, before)
			}
			for _, key := range []string{native, converted, noPlan} {
				want := counts
				if key != native {
					want = ReturnCounts{Pass: counts.Pass}
				}
				got, err := records.ReturnCounts(ctx, tx, key, 3, "default")
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("tree return %d: %s's counts = %+v, %v, want %+v", treeReturn, key, got, err, want)
				}
			}
		})
	}
}

// An issue's new generation keeps the task rows it leaves as history, under either counter rule.
// Both a new default and a plan carried from its start begin with zero counts.
// Their accrued counters follow the native rule on a later tree return.
func TestGenerationClearsKeepHistoricalTaskCounters(t *testing.T) {
	ctx, records := context.Background(), NewStore()
	for _, clear := range []struct {
		name string
		run  func(pgx.Tx, Issue) error
	}{
		{"ClearGeneration", func(tx pgx.Tx, issue Issue) error {
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			return err
		}},
		{"ClearChangeGeneration", func(tx pgx.Tx, issue Issue) error {
			return records.ClearChangeGeneration(ctx, tx, issue.Key, issue.Generation)
		}},
	} {
		for _, origin := range []struct {
			name   string
			legacy bool
			carry  bool
		}{
			{name: "native default"},
			{name: "converted started", legacy: true},
			{name: "native default carried from its start", carry: true},
			{name: "converted started carried from its start", legacy: true, carry: true},
		} {
			t.Run(clear.name+"/"+origin.name, func(t *testing.T) {
				st := migratedStore(t)
				issue := issueFixture(planIssue)
				issue.Tree = "LEGION-200"
				counts := ReturnCounts{Pass: 3, BackwardMoves: map[string]int{"reviewing-implementing": 2}}
				inTx(t, st, func(tx pgx.Tx) {
					seedAt(t, tx, issue, issue.Phase)
					must(t, records.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, "default", counts))
					_, err := tx.Exec(ctx, `update plan_tasks set legacy_phase_counts = $2 where issue = $1`, issue.Key, origin.legacy)
					must(t, err)
					var before, after string
					const historical = `select to_jsonb(t)::text from plan_tasks t where issue = $1 and generation = 3`
					must(t, tx.QueryRow(ctx, historical, issue.Key).Scan(&before))

					must(t, clear.run(tx, issue))
					issue.Generation++
					if origin.carry {
						must(t, records.CarryPlan(ctx, tx, issue.Key, issue.Generation-1, issue.Generation, false))
					}
					seedAt(t, tx, issue, phase.Admitted)
					seedAt(t, tx, issue, phase.Implementing)

					must(t, tx.QueryRow(ctx, historical, issue.Key).Scan(&after))
					if after != before {
						t.Fatalf("the historical task after %s = %s, want %s", clear.name, after, before)
					}
					got, err := records.ReturnCounts(ctx, tx, issue.Key, issue.Generation, "default")
					if err != nil || !reflect.DeepEqual(got, ReturnCounts{}) {
						t.Fatalf("the new generation's counts = %+v, %v, want zero", got, err)
					}
					must(t, records.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, "default", counts))
					root := issueFixture(issue.Tree)
					root.Parent, root.Generation = nil, issue.Generation+1
					seedAt(t, tx, root, phase.Admitted)
					_, err = records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
					must(t, err)
					got, err = records.ReturnCounts(ctx, tx, issue.Key, issue.Generation, "default")
					if err != nil || !reflect.DeepEqual(got, counts) {
						t.Fatalf("the new generation's counts after its tree returns = %+v, %v, want native counts %+v", got, err, counts)
					}
					must(t, tx.QueryRow(ctx, historical, issue.Key).Scan(&after))
					if after != before {
						t.Fatalf("the historical task after the tree return = %s, want %s", after, before)
					}
				})
			})
		}
	}
}

// An owner's plan holds an issue for two more reasons: its owner stopped its task, and it waits
// before its retro for the issues beneath it. Each is written and read back as any reason of a
// hold is, each issue seeded with its task stopped or held at its retro for that reason (seedAt).
func TestAHoldKeepsEachNewReason(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	for key, reason := range map[string]HoldReason{"LEGION-720": HoldTaskStopped, "LEGION-721": HoldForChildren} {
		issue := issueFixture(key)
		issue.Phase, issue.Hold = phase.Held, &Hold{From: phase.Retro, Reason: reason}
		inTx(t, st, func(tx pgx.Tx) {
			seedAt(t, tx, issue, issue.Phase)
			got, err := NewStore().Issue(ctx, tx, issue.Key)
			must(t, err)
			if got == nil || got.Hold == nil || *got.Hold != *issue.Hold {
				t.Fatalf("the hold of %s = %+v, want %+v", issue.Key, got, issue.Hold)
			}
		})
	}
	if HoldTaskStopped != "task-stopped" || HoldForChildren != "children" {
		t.Fatalf("the reasons are %q and %q, want task-stopped and children, the values the state serves", HoldTaskStopped, HoldForChildren)
	}
}
