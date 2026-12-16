package record_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// givenTaskFields are the fields of a PlanTask a plan's version gives, and its ID, the identity a
// read of the store gives, which PutPlan keys no row by. Every other field is where the task stands
// or what its walk keeps, which the task's moves write and PutPlan never does.
var givenTaskFields = []string{"ID", "Issue", "Generation", "Task", "PlanVersion", "BlockText", "Needs", "Merges", "StepsByDefault"}

// A plan's version gives at least one task: PutPlan refuses one that gives none, naming the tasks,
// so no test seeds a plan whose issue stands on task rows while it holds none.
func TestPutPlanRefusesAVersionThatGivesNoTask(t *testing.T) {
	st := migratedStore(t)
	v, _, _ := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) {
		err := NewStore().PutPlan(context.Background(), tx, v, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "gives no task") {
			t.Fatalf("PutPlan of a version with no task = %v, want it refused naming the missing tasks", err)
		}
	})
}

// A task PutPlan writes waits at no act, as both of the daemon's plan writers give it (the first
// step's default plan and an owner's version): a running task, its counts, its branch and every
// other field of where it stands or what its walk keeps are written by its moves. PutPlan refuses
// a task that sets any of them, naming the field, so a test cannot seed with one write a task the
// daemon only reaches through a move. The list of given fields is the test's: a field PlanTask
// gains is refused until PutPlan is shown to write it, so a new column cannot go unchecked.
func TestPutPlanRefusesEachFieldOfWhereATaskStands(t *testing.T) {
	st := migratedStore(t)
	fields := reflect.TypeFor[PlanTask]()
	for i := range fields.NumField() {
		field := fields.Field(i)
		if slices.Contains(givenTaskFields, field.Name) {
			continue
		}
		t.Run(field.Name, func(t *testing.T) {
			v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
			setNonZero(t, reflect.ValueOf(&tasks[0]).Elem().Field(i), field.Name)
			inTx(t, st, func(tx pgx.Tx) {
				err := NewStore().PutPlan(context.Background(), tx, v, tasks, steps)
				if err == nil || !strings.Contains(err.Error(), "("+field.Name+")") {
					t.Fatalf("PutPlan of a task whose %s is set = %v, want it refused naming %s", field.Name, err, field.Name)
				}
			})
		})
	}
}

// setNonZero sets v, the field named name, to a value other than its zero value, and to a state
// other than waiting for a TaskState.
func setNonZero(t *testing.T, v reflect.Value, name string) {
	t.Helper()
	switch {
	case v.Type() == reflect.TypeFor[TaskState]():
		v.Set(reflect.ValueOf(TaskRunning))
		return
	case v.Type() == reflect.TypeFor[TaskPlace]():
		v.Set(reflect.ValueOf(TaskPlace{Kind: PlaceStep, Position: 1}))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("set")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(1)
	case reflect.Uint64, reflect.Uint32, reflect.Uint:
		v.SetUint(1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		setNonZero(t, v.Index(0), name)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		setNonZero(t, key, name)
		setNonZero(t, value, name)
		m.SetMapIndex(key, value)
		v.Set(m)
	case reflect.Pointer:
		if v.Type() == reflect.TypeFor[*time.Time]() {
			at := planGivenAt
			v.Set(reflect.ValueOf(&at))
			return
		}
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(planGivenAt))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				setNonZero(t, v.Field(i), name)
				return
			}
		}
		t.Fatalf("field %s is a struct with no exported field to set", name)
	default:
		t.Fatalf("field %s is of kind %s, which the test cannot set", name, v.Kind())
	}
	if v.IsZero() {
		t.Fatalf("field %s is still its zero value", name)
	}
}

// An issue stands on its plan's task rows in every phase but admitted, awaiting_person, verifying
// and done (workflow's derivedStanding, which reads today's walk at no act for a run with no plan
// rows), so PutStanding refuses any other phase where the issue's generation holds no task row,
// naming the phase. Once the generation holds its plan, the same standing is written.
func TestPutStandingRefusesAPhaseOfTaskRowsWhereTheGenerationHoldsNone(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	for _, at := range []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting,
		phase.Retro, phase.Merging, phase.Step} {
		inTx(t, st, func(tx pgx.Tx) {
			err := NewStore().PutStanding(ctx, tx, issue, PhaseCopy{Phase: at})
			if err == nil || !strings.Contains(err.Error(), "(PhaseCopy.Phase)") {
				t.Fatalf("PutStanding at %s with no task rows = %v, want it refused naming the phase", at, err)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Admitted}))
		v, tasks, steps := ownersPlan(planIssue, issue.Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Implementing}))
	})
}

// A hold is part of the standing at held and of no other phase, and held always names one
// (record.TaskStanding): PutStanding refuses a hold beside another phase, and held with none,
// naming the hold.
func TestPutStandingRefusesAHoldTheStandingDoesNotHold(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	issue := issueFixture(planIssue)
	for version, stands := range []PhaseCopy{
		{Phase: phase.Implementing, Hold: &Hold{From: phase.Implementing, Reason: HoldEscalated}},
		{Phase: phase.Held},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			v, tasks, steps := ownersPlan(planIssue, issue.Generation, version+1, planOwner, planGivenAt)
			putPlan(t, tx, v, tasks, steps)
			err := NewStore().PutStanding(ctx, tx, issue, stands)
			if err == nil || !strings.Contains(err.Error(), "(PhaseCopy.Hold)") {
				t.Fatalf("PutStanding at %s with the hold %+v = %v, want it refused naming the hold", stands.Phase, stands.Hold, err)
			}
		})
	}
}

// Two phases stand on a state of the issue's own that the copy alone does not carry
// (workflow's derivedStanding): awaiting_children on its wait on its children, and verifying on
// its own state verifying, with or without task rows, and done with no task rows on its own state
// done. PutStanding refuses each without that state, naming the field it lacks.
func TestPutStandingRefusesAPhaseWithoutTheIssuesOwnStateItStandsOn(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		plan  bool
		field string
	}{
		{"awaiting_children with no wait on the children", phase.AwaitingChildren, true, "(Issue.ChildrenWait)"},
		{"verifying with no own state", phase.Verifying, true, "(Issue.OwnState)"},
		{"verifying with no own state and no task rows", phase.Verifying, false, "(Issue.OwnState)"},
		{"done with no own state and no task rows", phase.Done, false, "(Issue.OwnState)"},
	} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			issue := issueFixture(planIssue)
			if tc.plan {
				v, tasks, steps := ownersPlan(planIssue, issue.Generation, 1, planOwner, planGivenAt)
				putPlan(t, tx, v, tasks, steps)
			}
			err := NewStore().PutStanding(ctx, tx, issue, PhaseCopy{Phase: tc.at})
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("PutStanding of %s = %v, want it refused naming %s", tc.name, err, tc.field)
			}
		})
	}
}

// A task runs at a place of its line: its start moves it to its first step, and a later move to
// another place of it. MoveTask refuses a running task at no act, naming the place, and takes the
// same task to running at its first step.
func TestMoveTaskRefusesARunningTaskAtNoAct(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
		putPlan(t, tx, v, tasks, steps)
		err := NewStore().MoveTask(ctx, tx, tasks[0].ID, TaskPlace{}, TaskRunning)
		if err == nil || !strings.Contains(err.Error(), "(Place)") {
			t.Fatalf("MoveTask of a running task to no act = %v, want it refused naming the place", err)
		}
		must(t, NewStore().MoveTask(ctx, tx, tasks[0].ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
	})
}

// recordtest.PutPlan writes a plan of several tasks with each where the test says, by the writes
// that take a task there: a task running at a later step with its branch and its counts, a task
// held at its step for its reason, and a task its owner stopped before its first step, for its
// reason. It refuses, naming the task, a standing those writes cannot leave: a step the task does
// not have, and a running task at no act.
func TestPutPlanPutsEachTaskWhereTheDaemonsWritesLeaveIt(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	plan := func(version int) (PlanVersion, []PlanStep) {
		v, _, steps := ownersPlan(planIssue, 1, version, planOwner, planGivenAt)
		for _, task := range []string{"b", "c"} {
			steps = append(steps,
				PlanStep{Issue: planIssue, Generation: 1, Task: task, Position: 1, Role: planStepOne, Type: "implementation"},
				PlanStep{Issue: planIssue, Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: "review"})
		}
		return v, steps
	}
	task := func(id string) PlanTask {
		return PlanTask{Issue: planIssue, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Build " + id + ".", State: TaskWaiting}
	}
	inTx(t, st, func(tx pgx.Tx) {
		v, steps := plan(1)
		a, b, c := task("a"), task("b"), task("c")
		a.State, a.Place, a.Branch, a.Counts = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}, "legion/LEGION-208", ReturnCounts{Pass: 2, Rounds: 1}
		b.State, b.Place, b.HoldReason = TaskHeld, TaskPlace{Kind: PlaceStep, Position: 1}, HoldEscalated
		c.State, c.StoppedReason = TaskStopped, "the owner stopped it"
		tasks := []PlanTask{a, b, c}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		stored := readPlan(t, tx, planIssue, 1)
		for _, want := range tasks {
			got, _ := stored.TaskOf(want.Task)
			if got.ID != want.ID || got.State != want.State || got.Place != want.Place || got.Branch != want.Branch || got.Counts.Pass != want.Counts.Pass ||
				got.HoldReason != want.HoldReason || got.StoppedReason != want.StoppedReason {
				t.Fatalf("task %s stands as %+v, want %+v", want.Task, got, want)
			}
		}
	})
	for _, tc := range []struct {
		name  string
		place TaskPlace
		why   string
	}{
		{"a step the task does not have", TaskPlace{Kind: PlaceStep, Position: 3}, "no such step"},
		{"a running task at no act", TaskPlace{}, "(Place)"},
	} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			v, steps := plan(1)
			b := task("b")
			b.State, b.Place = TaskRunning, tc.place
			err := recordtest.PutPlan(ctx, tx, records, v, []PlanTask{task("a"), b, task("c")}, steps)
			if err == nil || !strings.Contains(err.Error(), "task b") || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("PutPlan of %s = %v, want it refused naming task b and %s", tc.name, err, tc.why)
			}
		})
	}
}
