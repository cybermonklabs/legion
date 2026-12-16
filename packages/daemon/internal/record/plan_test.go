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
	"github.com/sjawhar/legion/daemon/internal/plan"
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
	tasks[0].Counts = ReturnCounts{Pass: 3, Rounds: 2, ConflictRounds: 1, BackwardMoves: map[string]int{"reviewing-implementing": 2}, CapTold: 3}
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
	tasks[0].Counts = ReturnCounts{Pass: 2, Rounds: 1, BackwardMoves: map[string]int{"reviewing-implementing": 1}, CapTold: 1}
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

// An orphan's carry of its run (CarryPlan with carried true) carries where each task stands: its
// state, its place and its counts, so the orphan goes on at the step it stood at. An issue that ran
// before the release has no plan rows, and the carry writes none for it: it goes on as today.
func TestACarriedPlanKeepsWhereEachTaskStands(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
	tasks[0].Counts = ReturnCounts{Pass: 2, Rounds: 1, ConflictRounds: 1, BackwardMoves: map[string]int{"reviewing-implementing": 1}, CapTold: 1}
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
	tasks[0].Counts = ReturnCounts{Pass: 5, Rounds: 3, BackwardMoves: map[string]int{"reviewing-implementing": 3, "testing-implementing": 2}, CapTold: 3}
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
// phases row for an issue with none, where they lived before plans (record.PhaseRow's Pass, Rounds,
// ConflictRounds, BackwardMoves and CapTold): ReturnCounts and PutReturnCounts read and write the
// same place, and the write leaves every other column of that place as it was. A task the plan of
// an issue with plan rows does not hold is refused.
func TestReturnCountsLiveOnTheTaskOrOnTheImplementersRow(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
	const noPlan = "LEGION-209"
	implementer := PhaseRow{Issue: noPlan, Role: claim.RoleImplementer, Claim: "legion-legion-legion-209-implementer", HandoffCommit: "abc123", Entry: 3, Pass: 1}
	counts := ReturnCounts{Pass: 4, Rounds: 3, ConflictRounds: 1, BackwardMoves: map[string]int{"testing-implementing": 1, "reviewing-implementing": 2}, CapTold: 3}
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
		want.Pass, want.Rounds, want.ConflictRounds, want.BackwardMoves, want.CapTold = counts.Pass, counts.Rounds, counts.ConflictRounds, counts.BackwardMoves, counts.CapTold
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
	counts := ReturnCounts{Pass: 4, Rounds: 3, ConflictRounds: 2,
		BackwardMoves: map[string]int{"reviewing-implementing": 3}, CapTold: 3}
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
				counts := ReturnCounts{Pass: 3, Rounds: 2, ConflictRounds: 1,
					BackwardMoves: map[string]int{"reviewing-implementing": 2}, CapTold: 2}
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

type nestedFields struct {
	PartOf, Owner string
	Attests       []string
}

func nestedValues(task PlanTask) nestedFields {
	return nestedFields{PartOf: task.PartOf, Owner: task.Owner, Attests: task.Attests}
}

func TestNestedTaskDefinitionsSurvivePlanVersionsAndCarry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	const document = "dispatch://LEGION-208/artifact/plan"
	blocks := []plan.Block{
		{ID: "f", Type: plan.TaskBlockType, Attributes: map[string]string{"owner": "architect"}},
		{ID: "f1", Type: plan.TaskBlockType, Attributes: map[string]string{"parent": document + "#b-f", "steps": "implementer"}},
		{ID: "f2", Type: plan.TaskBlockType, Attributes: map[string]string{"parent": document + "#b-f", "steps": "implementer"}},
		{ID: "review", Type: plan.TaskBlockType, Attributes: map[string]string{"needs": "f1 f2", "attests": document + "#b-f1", "steps": "reviewer"}},
		{ID: "empty", Type: plan.TaskBlockType, Attributes: map[string]string{"attests": "", "steps": "tester"}},
		{ID: "top", Type: plan.TaskBlockType, Attributes: map[string]string{"steps": "tester"}},
	}
	parsed, err := plan.FromBlocks(planAuthor, document, 1, blocks)
	must(t, err)
	want := map[string]nestedFields{
		"f":      {Owner: "architect"},
		"f1":     {PartOf: "f"},
		"f2":     {PartOf: "f"},
		"review": {Attests: []string{"f1"}},
		"empty":  {Attests: []string{}},
		"top":    {},
	}
	var tasks []PlanTask
	for _, p := range parsed.Tasks {
		attests := p.Attests
		if p.AttestsSpecified && attests == nil {
			attests = []string{}
		}
		tasks = append(tasks, PlanTask{Issue: planIssue, Generation: 1, Task: p.ID, PlanVersion: 1,
			BlockText: p.Text, Needs: p.Needs, PartOf: p.PartOf, Owner: p.Owner, Attests: attests, State: TaskWaiting})
	}
	if len(tasks) != len(want) {
		t.Fatalf("parsed %d executable tasks, want %d", len(tasks), len(want))
	}
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) { putPlan(t, tx, v, tasks, nil) })

	ids := map[string]TaskID{}
	assertPlan := func(tx pgx.Tx, generation uint64, version int) {
		t.Helper()
		// A fresh store object and transaction read only the durable rows.
		got, err := NewStore().Plan(ctx, tx, planIssue, generation)
		must(t, err)
		if got == nil || got.Version.Generation != generation || got.Version.Version != version || len(got.Tasks) != len(want) {
			t.Fatalf("generation %d plan = %+v, want version %d with %d tasks", generation, got, version, len(want))
		}
		for id, expected := range want {
			task, ok := got.TaskOf(id)
			if !ok {
				t.Fatalf("generation %d lacks task %s", generation, id)
			}
			if task.ID.Issue() != planIssue || task.ID.Generation() != generation || task.ID.String() != id || task.PlanVersion != version {
				t.Errorf("task %s identity/version = %+v/%d, want %s/%d/%s version %d", id, task.ID, task.PlanVersion, planIssue, generation, id, version)
			}
			if generation == 1 {
				if earlier, seen := ids[id]; seen && earlier != task.ID {
					t.Errorf("task %s identity changed across versions", id)
				}
				ids[id] = task.ID
			}
			if fields := nestedValues(task); !reflect.DeepEqual(fields, expected) {
				t.Errorf("generation %d task %s fields = %#v, want %#v", generation, id, fields, expected)
			}
		}
	}
	inTx(t, st, func(tx pgx.Tx) { assertPlan(tx, 1, 1) })
	v.Version = 2
	for i := range tasks {
		tasks[i].PlanVersion = 2
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, nil)
		assertPlan(tx, 1, 2)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		assertPlan(tx, 1, 2)
		assertPlan(tx, 2, 2)
		assertPlan(tx, 3, 2)
	})
}

func TestAttestsBlockReferencesRetainPresenceAndResolve(t *testing.T) {
	const document = "dispatch://LEGION-208/artifact/plan"
	blocks := []plan.Block{
		{ID: "a", Type: plan.TaskBlockType},
		{ID: "b", Type: plan.TaskBlockType},
		{ID: "all", Type: plan.TaskBlockType, Attributes: map[string]string{"needs": "a b"}},
		{ID: "some", Type: plan.TaskBlockType, Attributes: map[string]string{"needs": "a b", "attests": document + "#b-a"}},
		{ID: "empty", Type: plan.TaskBlockType, Attributes: map[string]string{"needs": "a b", "attests": ""}},
	}
	p, err := plan.FromBlocks(planAuthor, document, 1, blocks)
	must(t, err)
	type attests struct {
		Attests          []string
		AttestsSpecified bool
	}
	want := map[string]attests{
		"all":   {},
		"some":  {Attests: []string{"a"}, AttestsSpecified: true},
		"empty": {AttestsSpecified: true},
	}
	for _, task := range p.Tasks {
		expected, ok := want[task.ID]
		if !ok {
			continue
		}
		got := attests{Attests: task.Attests, AttestsSpecified: task.AttestsSpecified}
		// The presence flag, not nil versus empty in the parsed slice, states explicit empty.
		if len(got.Attests) == 0 {
			got.Attests = nil
		}
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("task %s attests = %#v, want %#v", task.ID, got, expected)
		}
		delete(want, task.ID)
	}
	if len(want) != 0 {
		t.Fatalf("parsed plan lacks tasks %v", want)
	}
}

func TestInvalidAttestsReferencesAreNotAcceptedAsLocalTasks(t *testing.T) {
	const document = "dispatch://LEGION-208/artifact/plan"
	for _, tc := range []struct {
		name, reference string
		outside         bool
	}{
		{"missing", "missing", false},
		{"other issue", "dispatch://LEGION-209/artifact/plan#b-a", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := plan.FromBlocks(planAuthor, document, 1, []plan.Block{
				{ID: "a", Type: plan.TaskBlockType, Attributes: map[string]string{"steps": "implementer reviewer"}},
				{ID: "review", Type: plan.TaskBlockType, Attributes: map[string]string{"steps": "tester", "needs": "a", "attests": tc.reference}},
			})
			must(t, err)
			refs := p.Tasks[1].AttestsUnresolved
			if tc.outside {
				refs = p.Tasks[1].AttestsOutsideIssue
			}
			if !reflect.DeepEqual(refs, []string{tc.reference}) {
				t.Fatalf("invalid attests references = %v, want %q", refs, tc.reference)
			}
			found := false
			for _, refusal := range plan.Validate(p, plan.Deployment{Roles: plan.BuiltinRoles()}) {
				if refusal.Task == "review" && strings.Contains(refusal.Reason, tc.reference) {
					found = true
				}
			}
			if !found {
				t.Fatalf("no refusal of review named the invalid attestation reference %q", tc.reference)
			}
		})
	}
}

func TestOwnerRunsFenceAttemptsAndKeepConcurrentOwnersSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		var exists bool
		must(t, tx.QueryRow(ctx, `select to_regclass('plan_owner_runs') is not null`).Scan(&exists))
		if !exists {
			t.Fatal("the store has no durable plan_owner_runs table for sub-owner attempts")
		}
	})
	records := NewStore()
	type ownerRunFields struct {
		TaskID     TaskID
		Attempt    int64
		Claim      claim.Token
		Role       claim.Role
		StartedAt  time.Time
		EndedAt    *time.Time
		JoinedHead string
	}
	runFields := func(v OwnerRun) ownerRunFields {
		return ownerRunFields{TaskID: v.ID.Task(), Attempt: v.ID.Attempt(), Claim: v.Claim, Role: v.Role,
			StartedAt: v.StartedAt, EndedAt: v.EndedAt, JoinedHead: v.JoinedHead}
	}
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks := []PlanTask{
		{Issue: planIssue, Generation: 1, Task: "f", PlanVersion: 1, State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "g", PlanVersion: 1, State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "h", PlanVersion: 1, State: TaskWaiting},
	}
	for i := range tasks {
		tasks[i].Owner = "architect"
	}
	tasks = append(tasks,
		PlanTask{Issue: planIssue, Generation: 1, Task: "f1", PlanVersion: 1, PartOf: "f", State: TaskDone},
		PlanTask{Issue: planIssue, Generation: 1, Task: "g1", PlanVersion: 1, PartOf: "g", State: TaskDone})
	var f, g, h TaskID
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, nil)
		must(t, records.SetPassedHead(ctx, tx, planIssue, 1, "f1", "head-f1"))
		must(t, records.SetPassedHead(ctx, tx, planIssue, 1, "g1", "head-g1"))
		f, g = taskOf(t, tx, planIssue, 1, "f").ID, taskOf(t, tx, planIssue, 1, "g").ID
		h = taskOf(t, tx, planIssue, 1, "h").ID
	})
	const first claim.Token = "legion-legion-legion-208-sub-owner-f"
	const second claim.Token = "legion-legion-legion-208-sub-owner-g"
	start := func(tx pgx.Tx, task TaskID, token claim.Token) (OwnerRun, error) {
		return records.StartOwnerRun(ctx, tx, task, token, "architect", planGivenAt)
	}
	find := func(tx pgx.Tx, generation uint64, token claim.Token) (OwnerRun, bool) {
		r, ok, err := records.OwnerRunOfClaim(ctx, tx, planIssue, generation, token)
		must(t, err)
		return r, ok
	}
	findTask := func(tx pgx.Tx, task TaskID, latest bool) (OwnerRun, bool) {
		var r OwnerRun
		var ok bool
		var err error
		if latest {
			r, ok, err = records.LatestOwnerRunOfTask(ctx, tx, task)
		} else {
			r, ok, err = records.OwnerRunOfTask(ctx, tx, task)
		}
		must(t, err)
		return r, ok
	}
	stop := func(tx pgx.Tx, run OwnerRun) bool {
		stopped, err := records.StopOwnerRun(ctx, tx, run.ID)
		must(t, err)
		return stopped
	}
	finishAs := func(tx pgx.Tx, run OwnerRun, caller claim.Token, head string) bool {
		join, _, err := records.OwnerJoinOfRun(ctx, tx, run.ID)
		must(t, err)
		result, err := records.FinishOwnerRun(ctx, tx, run.ID, caller, OwnerReport{Head: head, JoinAttempt: join.Attempt, Verdict: "pass"}, OwnerJoinConfig{})
		must(t, err)
		return result == OwnerReportApplied
	}
	finish := func(tx pgx.Tx, run OwnerRun, head string) bool {
		return finishAs(tx, run, run.Claim, head)
	}
	join := func(tx pgx.Tx, run OwnerRun, head string) {
		t.Helper()
		snapshot, created, err := records.BeginOwnerJoin(ctx, tx, run.ID, run.Claim, "branch", OwnerJoinConfig{})
		must(t, err)
		if !created {
			t.Fatal("the owner's completed part did not start a join")
		}
		snapshot.Head = head
		applied, err := records.ApplyOwnerJoin(ctx, tx, snapshot, OwnerJoinConfig{})
		must(t, err)
		if !applied {
			t.Fatal("the current clean join was not accepted")
		}
	}
	var fRun, gRun OwnerRun
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		fRun, err = start(tx, f, first)
		must(t, err)
		gRun, err = start(tx, g, second)
		must(t, err)
	})
	parsedID, err := ParseOwnerRunID(fRun.ID.String())
	must(t, err)
	if parsedID != fRun.ID || parsedID.Task() != f || parsedID.Attempt() != 1 {
		t.Fatal("the owner-run ID did not survive its wire round trip")
	}
	for _, invalid := range []string{"", "not an id", fRun.ID.String() + "="} {
		if _, err := ParseOwnerRunID(invalid); err == nil {
			t.Fatalf("invalid owner-run ID %q was accepted", invalid)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		v.Version = 2
		for i := range tasks {
			tasks[i].PlanVersion = 2
		}
		a := PlanTask{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 2, Owner: "architect", State: TaskWaiting}
		putPlan(t, tx, v, append([]PlanTask{a}, tasks...), nil)
		current, found := findTask(tx, f, false)
		if !found || runFields(current).Claim != first || runFields(current).Attempt != runFields(fRun).Attempt {
			t.Fatal("adding an earlier-sorting owner task reassigned the existing owner")
		}
	})
	for _, tc := range []struct {
		task  TaskID
		token claim.Token
	}{
		{f, "legion-legion-legion-208-sub-owner-other"}, // The task already has an open run.
		{h, first}, // A claim cannot be open on two tasks.
	} {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		_, err = start(tx, tc.task, tc.token)
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Fatal("a second open owner run was accepted for an occupied task or claim")
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, tc := range []struct {
			token claim.Token
			task  string
		}{{first, "f"}, {second, "g"}} {
			r, ok := find(tx, 1, tc.token)
			got := runFields(r)
			if !ok || got.TaskID.Issue() != planIssue || got.TaskID.Generation() != 1 || got.TaskID.String() != tc.task ||
				got.Attempt != 1 || got.Claim != tc.token || got.Role != "architect" ||
				!got.StartedAt.Equal(planGivenAt) || got.EndedAt != nil || got.JoinedHead != "" {
				t.Fatalf("owner run for %s = %+v, found %v", tc.task, got, ok)
			}
		}
		if _, ok := find(tx, 2, first); ok {
			t.Fatal("a claim from generation 1 appeared in generation 2")
		}
		if r, ok := findTask(tx, f, false); !ok || runFields(r).Attempt != runFields(fRun).Attempt || runFields(r).Claim != first {
			t.Fatal("replaying the task did not find its existing owner run")
		}
		if finish(tx, fRun, "joined-f") {
			t.Fatal("owner report passed without a completed join")
		}
		join(tx, fRun, "joined-f")
		if finishAs(tx, fRun, second, "wrong-claim") {
			t.Fatal("a sibling claim completed the other owner's run")
		}
		if _, ok := find(tx, 1, first); !ok {
			t.Fatal("the wrong-claim completion changed the owner's open run")
		}
		if !finish(tx, fRun, "joined-f") {
			t.Fatal("the current owner run did not accept its joined report")
		}
		var joined string
		var ended *time.Time
		must(t, tx.QueryRow(ctx, `select joined_head, ended_at from plan_owner_runs
			where issue = $1 and generation = 1 and task = 'f' and attempt = 1`, planIssue).Scan(&joined, &ended))
		if joined != "joined-f" || ended == nil {
			t.Fatalf("finished owner run has joined head %q and end %v", joined, ended)
		}
		if _, ok := find(tx, 1, second); !ok {
			t.Fatal("finishing f closed the concurrent owner of g")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		next, err := start(tx, f, first)
		must(t, err)
		if got := runFields(next); got.Attempt != 2 {
			t.Fatalf("the replacement attempt = %+v, want attempt 2", got)
		}
		if next.ID == fRun.ID {
			t.Fatal("two owner attempts received the same opaque identity")
		}
		if finish(tx, fRun, "stale") {
			t.Fatal("an old attempt ended its replacement")
		}
		if r, ok := find(tx, 1, first); !ok || runFields(r).Attempt != 2 {
			t.Fatalf("the replacement owner run is not open: %+v, %v", runFields(r), ok)
		}
		join(tx, next, "joined-again")
		join(tx, gRun, "joined-g")
		if !finish(tx, next, "joined-again") || !finish(tx, gRun, "joined-g") {
			t.Fatal("current owner reports did not end their own runs")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		open, err := start(tx, f, first)
		must(t, err)
		before := runFields(open)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, false))
		if _, found := find(tx, 3, first); found {
			t.Fatal("a fresh rerun inherited an open owner run")
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if _, found := find(tx, 1, first); found {
			t.Fatal("the carried owner run is still open in its old generation")
		}
		carried, found := find(tx, 2, first)
		if !found {
			t.Fatal("the carried generation lost its open owner run")
		}
		got := runFields(carried)
		if got.TaskID.Issue() != planIssue || got.TaskID.Generation() != 2 || got.TaskID.String() != "f" ||
			got.Attempt != before.Attempt || got.Claim != first || got.Role != before.Role ||
			!got.StartedAt.Equal(before.StartedAt) || got.JoinedHead != before.JoinedHead {
			t.Fatalf("carried owner run = %+v, want generation 2 with the original attempt and binding %+v", got, before)
		}
		if finish(tx, open, "stale-generation") {
			t.Fatal("the old generation finished the carried owner run")
		}
		join(tx, carried, "joined-carried")
		if !finish(tx, carried, "joined-carried") {
			t.Fatal("the carried owner run could not finish")
		}
		carriedTask := taskOf(t, tx, planIssue, 2, "f").ID
		resumed, err := start(tx, carriedTask, first)
		must(t, err)
		if !stop(tx, resumed) || stop(tx, resumed) {
			t.Fatal("system stop did not stop the current attempt exactly once")
		}
		var stoppedHead string
		var stoppedAt *time.Time
		must(t, tx.QueryRow(ctx, `select coalesce(joined_head, ''), ended_at from plan_owner_runs
			where issue = $1 and generation = 2 and task = 'f' and attempt = $2`,
			planIssue, runFields(resumed).Attempt).Scan(&stoppedHead, &stoppedAt))
		if stoppedHead != "" || stoppedAt == nil {
			t.Fatalf("a system stop recorded head %q and end %v", stoppedHead, stoppedAt)
		}
		if _, found := findTask(tx, carriedTask, false); found {
			t.Fatal("the stopped owner attempt is still open")
		}
		if latest, found := findTask(tx, carriedTask, true); !found || runFields(latest).Claim != first ||
			runFields(latest).Attempt != runFields(resumed).Attempt {
			t.Fatal("latest owner run did not retain the stopped attempt's claim")
		}
		replacement, err := start(tx, carriedTask, first)
		must(t, err)
		if replacement.ID == resumed.ID {
			t.Fatal("resuming the same claim reused the stopped attempt's identity")
		}
		if stop(tx, resumed) || finish(tx, resumed, "late-report") {
			t.Fatal("the stopped attempt stopped or reported for its replacement")
		}
		if latest, found := findTask(tx, carriedTask, false); !found ||
			runFields(latest).Attempt != runFields(replacement).Attempt {
			t.Fatal("the replacement owner did not stay open")
		}
	})
}

func TestOwnerPlaceHasRunningStandingWithoutADeclaredStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	task := PlanTask{Issue: planIssue, Generation: 1, Task: "f", PlanVersion: 1, Owner: "architect", State: TaskWaiting}
	owner := TaskPlace{Kind: PlaceOwner}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, []PlanTask{task}, nil)
		id := taskOf(t, tx, planIssue, 1, "f").ID
		must(t, records.MoveTask(ctx, tx, id, owner, TaskRunning))
	})
	inTx(t, st, func(tx pgx.Tx) {
		stored := readPlan(t, tx, planIssue, 1)
		got, ok := stored.TaskOf("f")
		if !ok || got.State != TaskRunning || got.Place != owner || !got.Place.Started() {
			t.Fatalf("owner task = %+v, found %v, want a started owner at position zero", got, ok)
		}
		if at := PhaseAt(Line(stored.Steps["f"], false), got.Place, got.State); at != phase.Step {
			t.Fatalf("running owner phase = %q, want %q", at, phase.Step)
		}
		if _, ok := StepAt(stored.Steps["f"], got.Place); ok || len(stored.Steps["f"]) != 0 {
			t.Fatal("the owner act appeared as a declared plan step")
		}
		running, err := stored.Running()
		must(t, err)
		if len(running) != 0 {
			t.Fatalf("the public step projection exposed an owner act: %+v", running)
		}
		var starts int
		must(t, tx.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and generation = 1 and task = 'f'`, planIssue).Scan(&starts))
		if starts != 0 {
			t.Fatalf("the owner act fabricated %d step starts", starts)
		}
	})
}

func TestOwnerJoinFencesTheCompletePartSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, records := migratedStore(t), NewStore()
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks := []PlanTask{
		{Issue: planIssue, Generation: 1, Task: "f", PlanVersion: 1, Owner: "architect", State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 1, PartOf: "f", State: TaskDone},
		{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: 1, PartOf: "f", State: TaskDone},
		{Issue: planIssue, Generation: 1, Task: "c", PlanVersion: 1, PartOf: "f", Needs: []string{"a", "b"}, State: TaskDone},
	}
	const owner claim.Token = "legion-legion-legion-208-sub-owner-f"
	var run OwnerRun
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, nil)
		for _, id := range []string{"a", "b", "c"} {
			must(t, records.SetPassedHead(ctx, tx, planIssue, 1, id, "head-"+id))
		}
		must(t, records.SetJoinedHeads(ctx, tx, planIssue, 1, "c", "joined-c", nil))
		var err error
		run, err = records.StartOwnerRun(ctx, tx, taskOf(t, tx, planIssue, 1, "f").ID, owner, "architect", planGivenAt)
		must(t, err)
	})
	begin := func(tx pgx.Tx) OwnerJoin {
		t.Helper()
		snapshot, created, err := records.BeginOwnerJoin(ctx, tx, run.ID, owner, "branch", OwnerJoinConfig{})
		must(t, err)
		if !created {
			t.Fatal("current part snapshot did not create a join")
		}
		return snapshot
	}
	stale := func(tx pgx.Tx, snapshot OwnerJoin) {
		t.Helper()
		current, err := records.OwnerJoinCurrent(ctx, tx, snapshot, OwnerJoinConfig{})
		must(t, err)
		if current {
			t.Fatal("an obsolete join remained executable")
		}
		snapshot.Head = "obsolete"
		applied, err := records.ApplyOwnerJoin(ctx, tx, snapshot, OwnerJoinConfig{})
		must(t, err)
		if applied {
			t.Fatal("an obsolete join result was accepted")
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		snapshot := begin(tx)
		if !reflect.DeepEqual(snapshot.SourceHeads, map[string]string{"c": "head-c", "work:c": "joined-c"}) ||
			!reflect.DeepEqual(snapshot.PartHeads, map[string]string{"a": "head-a", "b": "head-b", "c": "head-c", "work:c": "joined-c"}) {
			t.Fatalf("sink sources %v, all part heads %v", snapshot.SourceHeads, snapshot.PartHeads)
		}
		replay, created, err := records.BeginOwnerJoin(ctx, tx, run.ID, owner, "branch", OwnerJoinConfig{})
		must(t, err)
		if created || replay.Attempt != snapshot.Attempt || replay.Branch != snapshot.Branch {
			t.Fatal("reconciliation changed the pending join")
		}
		v.Version = 2
		for i := range tasks {
			tasks[i].PlanVersion = 2
		}
		putPlan(t, tx, v, tasks, nil)
		stale(tx, snapshot)
		snapshot = begin(tx)
		must(t, records.SetPassedHead(ctx, tx, planIssue, 1, "a", "new-head-a"))
		stale(tx, snapshot)
		snapshot = begin(tx)
		snapshot.Head = "joined-result"
		applied, err := records.ApplyOwnerJoin(ctx, tx, snapshot, OwnerJoinConfig{})
		must(t, err)
		if !applied {
			t.Fatal("the current joined result was refused")
		}
		if finished, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, OwnerReport{Head: "other-head", JoinAttempt: snapshot.Attempt, Verdict: "pass"}, OwnerJoinConfig{}); err != nil || finished != OwnerReportRefused {
			t.Fatalf("a different joined head finished the run: %v, %v", finished, err)
		}
		must(t, records.SetPassedHead(ctx, tx, planIssue, 1, "a", "newer-head-a"))
		if finished, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, OwnerReport{Head: "joined-result", JoinAttempt: snapshot.Attempt, Verdict: "pass"}, OwnerJoinConfig{}); err != nil || finished != OwnerReportRefused {
			t.Fatalf("a changed nonsink head finished an old join: %v, %v", finished, err)
		}
		oldEpoch := snapshot.Attempt
		snapshot = begin(tx)
		snapshot.Head = "joined-result"
		applied, err = records.ApplyOwnerJoin(ctx, tx, snapshot, OwnerJoinConfig{})
		must(t, err)
		if !applied {
			t.Fatal("the refreshed join was refused")
		}
		oldReport := OwnerReport{Head: snapshot.Head, JoinAttempt: oldEpoch, Verdict: "pass", Summary: "parts passed"}
		if result, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, oldReport, OwnerJoinConfig{}); err != nil || result != OwnerReportRefused {
			t.Fatalf("an old epoch at the same head = %s, %v", result, err)
		}
		report := OwnerReport{Head: snapshot.Head, JoinAttempt: snapshot.Attempt, Verdict: "pass", Summary: "parts passed"}
		finished, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, report, OwnerJoinConfig{})
		must(t, err)
		if finished != OwnerReportApplied {
			t.Fatal("the current joined report was refused")
		}
		if result, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, report, OwnerJoinConfig{}); err != nil || result != OwnerReportReplayed {
			t.Fatalf("exact retry = %s, %v, want replayed", result, err)
		}
		changed := report
		changed.Summary = "different report"
		if result, err := records.FinishOwnerRun(ctx, tx, run.ID, owner, changed, OwnerJoinConfig{}); err != nil || result != OwnerReportRefused {
			t.Fatalf("changed retry = %s, %v, want refused", result, err)
		}
		if result, err := records.FinishOwnerRun(ctx, tx, run.ID, "different-claim", report, OwnerJoinConfig{}); err != nil || result != OwnerReportRefused {
			t.Fatalf("wrong-claim retry = %s, %v, want refused", result, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		task := taskOf(t, tx, planIssue, 1, "f").ID
		run, err = records.StartOwnerRun(ctx, tx, task, owner, "architect", planGivenAt)
		must(t, err)
		old := begin(tx)
		stopped, err := records.StopOwnerRun(ctx, tx, run.ID)
		must(t, err)
		if !stopped {
			t.Fatal("could not stop owner attempt")
		}
		run, err = records.StartOwnerRun(ctx, tx, task, owner, "architect", planGivenAt)
		must(t, err)
		stale(tx, old)
		pending := begin(tx)
		if pending.Branch == old.Branch {
			t.Fatal("a replacement owner attempt reused the old join branch")
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		stale(tx, pending)
		carried, found, err := records.OwnerRunOfClaim(ctx, tx, planIssue, 2, owner)
		must(t, err)
		if !found {
			t.Fatal("the carried owner run is missing")
		}
		reissued, created, err := records.BeginOwnerJoin(ctx, tx, carried.ID, owner, "branch", OwnerJoinConfig{})
		must(t, err)
		if !created || reissued.Attempt <= pending.Attempt || reissued.Branch == pending.Branch {
			t.Fatalf("carried pending join was not reissued: %+v", reissued)
		}
	})
}

// An owner join must snapshot the heads at which its non-descendant attesters read the owner's
// parts, so later evidence that changes those read heads invalidates an earlier clean result even
// though the part heads do not move.
func TestOwnerJoinFencesRequiredAttestationHeads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, records := migratedStore(t), NewStore()
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks := []PlanTask{
		{Issue: planIssue, Generation: 1, Task: "f", PlanVersion: 1, Owner: "architect", State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 1, PartOf: "f", State: TaskDone},
		// t reviews a from outside the owner; h reads the owner itself and must be excluded.
		{Issue: planIssue, Generation: 1, Task: "t", PlanVersion: 1, Needs: []string{"a"}, State: TaskDone},
		{Issue: planIssue, Generation: 1, Task: "h", PlanVersion: 1, Needs: []string{"f"}, State: TaskWaiting},
	}
	const owner claim.Token = "legion-legion-legion-208-sub-owner-f"
	attest := func(tx pgx.Tx, attester, read string, entry int64) {
		must(t, records.PutAttestation(ctx, tx, Attestation{Issue: planIssue, Generation: 1, Task: "a",
			Attester: attester, Position: 1, Entry: entry, Attempt: 1, SourceHead: "head-a", ReadHead: read, Verdict: "pass"}))
	}
	var run OwnerRun
	inTx(t, st, func(tx pgx.Tx) {
		for i := range tasks {
			tasks[i].StepsByDefault = true
		}
		putPlan(t, tx, v, tasks, []PlanStep{
			{Issue: planIssue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: planIssue, Generation: 1, Task: "t", Position: 1, Role: "reviewer", Type: "testing"},
		})
		must(t, records.SetPassedHead(ctx, tx, planIssue, 1, "a", "head-a"))
		attest(tx, "t", "t-read", 1)
		attest(tx, "h", "h-read", 1) // h reads f, so its evidence is excluded.
		var err error
		run, err = records.StartOwnerRun(ctx, tx, taskOf(t, tx, planIssue, 1, "f").ID, owner, "architect", planGivenAt)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		snapshot, created, err := records.BeginOwnerJoin(ctx, tx, run.ID, owner, "branch", OwnerJoinConfig{})
		must(t, err)
		if !created {
			t.Fatal("the owner join did not start")
		}
		if !reflect.DeepEqual(snapshot.AttestationHeads, map[string]string{"attestation:a:t:1": "t-read"}) {
			t.Fatalf("attestation heads = %v, want only the external attester's read head", snapshot.AttestationHeads)
		}
		if ok, err := records.OwnerJoinCurrent(ctx, tx, snapshot, OwnerJoinConfig{}); err != nil || !ok {
			t.Fatalf("a fresh join was not current: %v, %v", ok, err)
		}
		// The attester re-reads the owner at a new head; the part head is unchanged.
		attest(tx, "t", "t-reread", 2)
		if ok, err := records.OwnerJoinCurrent(ctx, tx, snapshot, OwnerJoinConfig{}); err != nil || ok {
			t.Fatalf("a changed attestation read head left an old join current: %v, %v", ok, err)
		}
	})
}
