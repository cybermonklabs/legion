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
var givenTaskFields = []string{"ID", "Issue", "Generation", "Task", "BlockID", "PlanVersion", "BlockText", "Needs", "Merges", "StepsByDefault"}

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

// The block identity belongs to the plan version, not to the task's runtime standing.
func TestPutPlanWritesAndKeepsTheTaskBlockIdentity(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	records := NewStore()
	blockID := planIssue + "/plan-md#build@1"
	inTx(t, st, func(tx pgx.Tx) {
		v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
		tasks[0].BlockID = blockID
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err != nil {
			t.Fatal(err)
		}
		readBlock := func() string {
			stored, err := records.Plan(ctx, tx, planIssue, 1)
			if err != nil {
				t.Fatal(err)
			}
			task, ok := stored.TaskOf(tasks[0].Task)
			if !ok {
				t.Fatal("the plan did not give its task")
			}
			return task.BlockID
		}
		if got := readBlock(); got != blockID {
			t.Errorf("the new plan stored block identity %q, want %q", got, blockID)
		}
		v, tasks, steps = ownersPlan(planIssue, 1, 2, planOwner, planGivenAt)
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatal(err)
		}
		if got := readBlock(); got != blockID {
			t.Errorf("a version with no block identity left %q, want the earlier %q", got, blockID)
		}
	})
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

// Three phases stand on a state of the issue's own that the copy alone does not carry
// (workflow's derivedStanding): awaiting_children on its wait on its children, awaiting_person on
// its wait on a person (Issue.Awaiting, which changes with that phase), and verifying on its own
// state verifying, with or without task rows, and done with no task rows on its own state done.
// PutStanding refuses each without that state, naming the field it lacks.
func TestPutStandingRefusesAPhaseWithoutTheIssuesOwnStateItStandsOn(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		plan  bool
		field string
	}{
		{"awaiting_children with no wait on the children", phase.AwaitingChildren, true, "(Issue.ChildrenWait)"},
		{"awaiting_person with no wait on a person", phase.AwaitingPerson, false, "(Issue.Awaiting)"},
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

// A start is StartTask's, and a task runs at a place of its line: MoveTask refuses to take a waiting
// task to running, naming its state, and refuses a running task at no act, naming the place; it
// takes the task StartTask started at its first step to its second.
func TestMoveTaskRefusesAStartAndARunningTaskAtNoAct(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		v, tasks, steps := startPlan(1)
		putPlan(t, tx, v, tasks, steps)
		if err := records.MoveTask(ctx, tx, tasks[0].ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning); err == nil ||
			!strings.Contains(err.Error(), "(State)") {
			t.Fatalf("MoveTask of the waiting task a to running = %v, want it refused naming its state", err)
		}
		_, err := records.StartTask(ctx, tx, tasks[0].ID, TaskPlace{Kind: PlaceStep, Position: 1}, planGivenAt)
		must(t, err)
		if err := records.MoveTask(ctx, tx, tasks[0].ID, TaskPlace{}, TaskRunning); err == nil || !strings.Contains(err.Error(), "(Place)") {
			t.Fatalf("MoveTask of the running task a to no act = %v, want it refused naming the place", err)
		}
		must(t, records.MoveTask(ctx, tx, tasks[0].ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskRunning))
	})
}

// startPlan is version version of the plan of planIssue at generation 1 with tasks a, b and c, each
// waiting, a needing nothing and c needing a, and b and c each with an implementer's step and a
// reviewer's.
func startPlan(version int) (PlanVersion, []PlanTask, []PlanStep) {
	v, tasks, steps := ownersPlan(planIssue, 1, version, planOwner, planGivenAt)
	tasks[0].Needs = nil
	for _, task := range []string{"b", "c"} {
		steps = append(steps,
			PlanStep{Issue: planIssue, Generation: 1, Task: task, Position: 1, Role: planStepOne, Type: "implementation"},
			PlanStep{Issue: planIssue, Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: "review"})
	}
	tasks = append(tasks,
		PlanTask{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: version, BlockText: "Build b.", State: TaskWaiting},
		PlanTask{Issue: planIssue, Generation: 1, Task: "c", PlanVersion: version, BlockText: "Build c.", Needs: []string{"a"}, State: TaskWaiting})
	return v, tasks, steps
}

// StartTask is the one write of a start: the first task to start takes the issue's own branch and
// waits for no join; a later task takes a branch of its own and its step waits for its join; a
// task waits for its need to finish its steps, and starts on its own branch once it has, waiting
// for the join of its need. A start of a running task, and of a task whose need has not finished,
// is refused, naming why.
func TestStartTaskWritesTheBranchTheMoveAndTheJoinWait(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	first := TaskPlace{Kind: PlaceStep, Position: 1}
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		v, tasks, steps := startPlan(1)
		putPlan(t, tx, v, tasks, steps)
		id := func(task string) TaskID { return taskOf(t, tx, planIssue, 1, task).ID }
		for _, tc := range []struct {
			task    string
			branch  string
			attempt int
		}{
			{"a", "legion/" + planIssue, 0},
			{"b", "legion/" + planIssue + ".b", 1},
		} {
			attempt, err := records.StartTask(ctx, tx, id(tc.task), first, planGivenAt)
			must(t, err)
			got := taskOf(t, tx, planIssue, 1, tc.task)
			if attempt != tc.attempt || got.State != TaskRunning || got.Place != first || got.Branch != tc.branch || got.JoinAttempt != tc.attempt ||
				(got.StepWait == StepWaitJoin) != (tc.attempt > 0) {
				t.Fatalf("the start of task %s answered attempt %d and left %+v, want running at its first step on %s with join attempt %d",
					tc.task, attempt, got, tc.branch, tc.attempt)
			}
		}
		if _, err := records.StartTask(ctx, tx, id("c"), first, planGivenAt); err == nil || !strings.Contains(err.Error(), "need a") {
			t.Fatalf("the start of task c before its need a finished = %v, want it refused naming the need", err)
		}
		if got := taskOf(t, tx, planIssue, 1, "c"); got.Branch != "" || got.State != TaskWaiting {
			t.Fatalf("the refused start of c left %+v, want waiting with no branch", got)
		}
		if _, err := records.StartTask(ctx, tx, id("a"), first, planGivenAt); err == nil || !strings.Contains(err.Error(), "(State)") {
			t.Fatalf("the start of the running task a = %v, want it refused naming its state", err)
		}
		must(t, records.MoveTask(ctx, tx, id("a"), TaskPlace{Kind: PlaceStep, Position: 2}, TaskDone))
		if _, err := records.StartTask(ctx, tx, id("c"), TaskPlace{Kind: PlaceStep, Position: 3}, planGivenAt); err == nil {
			t.Fatal("start of c at a step it does not have was accepted")
		}
		if got := taskOf(t, tx, planIssue, 1, "c"); got.Branch != "" || got.State != TaskWaiting {
			t.Fatalf("the refused move of c left %+v, want waiting with no branch", got)
		}
		attempt, err := records.StartTask(ctx, tx, id("c"), first, planGivenAt)
		must(t, err)
		if got := taskOf(t, tx, planIssue, 1, "c"); attempt != 1 || got.Branch != "legion/"+planIssue+".c" || got.StepWait != StepWaitJoin {
			t.Fatalf("the start of task c after its need finished answered attempt %d and left %+v, want its own branch and a wait for its join", attempt, got)
		}
	})
}

// recordtest.PutPlan starts each task through the one write of a start (Store.StartTask) and the
// end of its join (Store.EndJoin), then takes it where the test says: task a runs at its second
// step on the issue's branch with its counts, b is held at its first step on its own branch with its
// join ended, and c, whose need a has not finished, stays stopped where its owner stopped it before
// its first step. A field the test leaves unset takes what those writes leave, and a field it sets
// must be what they leave: the helper refuses, naming the task and why, a branch the start does not
// give, a join attempt it did not write, a start before a need finished, a step the task does not
// have and a running task at no act. A test that asks for b's join wait keeps it.
func TestPutPlanStartsEachTaskAsTheDaemonDoes(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		v, tasks, steps := startPlan(1)
		tasks[0].State, tasks[0].Place, tasks[0].Counts = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}, ReturnCounts{Pass: 2}
		tasks[1].State, tasks[1].Place, tasks[1].HoldReason = TaskHeld, TaskPlace{Kind: PlaceStep, Position: 1}, HoldEscalated
		tasks[2].State, tasks[2].StoppedReason = TaskStopped, "the owner stopped it"
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		for _, want := range []struct {
			task    string
			branch  string
			attempt int
		}{{"a", "legion/" + planIssue, 0}, {"b", "legion/" + planIssue + ".b", 1}, {"c", "", 0}} {
			got := taskOf(t, tx, planIssue, 1, want.task)
			given := tasks[slices.IndexFunc(tasks, func(task PlanTask) bool { return task.Task == want.task })]
			if got.Branch != want.branch || got.JoinAttempt != want.attempt || got.StepWait != StepWaitNone || !reflect.DeepEqual(got, given) {
				t.Fatalf("task %s stands as %+v, and the test's task reads %+v; want branch %q, join attempt %d and no wait, the test's task as stored",
					want.task, got, given, want.branch, want.attempt)
			}
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		v, tasks, steps := startPlan(1)
		tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}
		tasks[1].State, tasks[1].Place, tasks[1].StepWait = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, StepWaitJoin
		tasks[1].WaitedStart = WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		if got := taskOf(t, tx, planIssue, 1, "b"); got.StepWait != StepWaitJoin || got.JoinAttempt != 1 {
			t.Fatalf("task b, whose join wait the test asked for, stands as %+v, want its step waiting for join attempt 1", got)
		}
	})
	for _, tc := range []struct {
		name string
		set  func(tasks []PlanTask)
		why  string
	}{
		{"a branch the start does not give", func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place, tasks[1].Branch = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "legion/"+planIssue+".x"
		}, "(Branch)"},
		{"a join attempt the start did not write", func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place, tasks[1].JoinAttempt = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, 2
		}, "(JoinAttempt)"},
		{"a start before its need finished", func(tasks []PlanTask) {
			tasks[2].State, tasks[2].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}
		}, "need a"},
		{"a step the task does not have", func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 3}
		}, "no such step"},
		{"a running task at no act", func(tasks []PlanTask) { tasks[1].State = TaskRunning }, "(Place)"},
		{"a join wait with nothing its start kept", func(tasks []PlanTask) {
			tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}
			tasks[1].State, tasks[1].Place, tasks[1].StepWait = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, StepWaitJoin
		}, "(WaitedStart)"},
	} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			v, tasks, steps := startPlan(1)
			tc.set(tasks)
			err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps)
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("PutPlan of %s = %v, want it refused naming %s", tc.name, err, tc.why)
			}
		})
	}
}

// A run that takes task attestations writes a task's heads at the end of its join (Store.EndJoin)
// and at a step's pass (Store.PassStep), and its move to done leaves a task that does not merge
// passed (DoneState); a run that takes none writes no head and leaves every such task done. In a
// plan whose c needs a and b, c is the one task that merges. So recordtest.PutPlan writes, in a run
// that takes them, b passed at its last step with its pass's head as both its passed head and its
// joined head, and refuses, naming the field: a passed head or a joined head in a run that takes
// none, a passed task there, c passed in a run that takes them, and there a task past the end of
// its join that names no head the join left and a task past its last implementation step that
// names no head of that step's pass.
func TestPutPlanWritesHeadsAndPassedTasksOnlyAsTheRunsModeDoes(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	attested := func(tx pgx.Tx) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
	}
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		attested(tx)
		v, tasks, steps := startPlan(1)
		tasks[2].Needs = []string{"a", "b"}
		tasks[1].State, tasks[1].Place, tasks[1].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-b"
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		if got := taskOf(t, tx, planIssue, 1, "b"); got.State != TaskPassed || got.PassedHead != "head-b" || got.JoinedHead != "head-b" {
			t.Fatalf("task b stands as %+v, want it passed with head-b as its passed head and its joined head", got)
		}
	})
	for _, tc := range []struct {
		name     string
		attested bool
		set      func(tasks []PlanTask)
		why      string
	}{
		{"a passed head in a run that takes no task attestations", false, func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place, tasks[1].PassedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}, "head-b"
		}, "(PassedHead)"},
		{"a joined head in a run that takes no task attestations", false, func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place, tasks[1].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "head-b"
		}, "(JoinedHead)"},
		{"a passed task in a run that takes no task attestations", false, func(tasks []PlanTask) {
			tasks[1].State, tasks[1].Place = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}
		}, "(State)"},
		{"a passed task that merges", true, func(tasks []PlanTask) {
			tasks[2].Needs = []string{"a", "b"}
			tasks[0].State, tasks[0].Place, tasks[0].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-a"
			tasks[1].State, tasks[1].Place, tasks[1].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-b"
			tasks[2].State, tasks[2].Place, tasks[2].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-c"
		}, "(State)"},
		{"a task past its join's end with no head the join left", true, func(tasks []PlanTask) {
			tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}
			tasks[1].State, tasks[1].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}
		}, "(JoinedHead)"},
		{"a task past its last implementation step with no head of its pass", true, func(tasks []PlanTask) {
			tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
		}, "(PassedHead)"},
	} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			if tc.attested {
				attested(tx)
			}
			v, tasks, steps := startPlan(1)
			tc.set(tasks)
			err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps)
			if err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Fatalf("PutPlan of %s = %v, want it refused naming %s", tc.name, err, tc.why)
			}
		})
	}
}

func TestPutTasksRefusesAPassedHeadWhileTheFirstJoinWaits(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
		v, tasks, steps := startPlan(1)
		first := TaskPlace{Kind: PlaceStep, Position: 1}
		tasks[0].State, tasks[0].Place = TaskRunning, first
		tasks[1].State, tasks[1].Place, tasks[1].StepWait = TaskRunning, first, StepWaitJoin
		tasks[1].WaitedStart = WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))

		want := []PlanTask{{Issue: planIssue, Generation: 1, Task: "b", State: TaskRunning, Place: first,
			StepWait: StepWaitJoin, PassedHead: "too-early"}}
		if err := recordtest.PutTasks(ctx, tx, records, planGivenAt, want); err == nil || !strings.Contains(err.Error(), "(PassedHead)") {
			t.Fatalf("PutTasks of a pass during b's first join wait = %v, want a refusal naming PassedHead", err)
		}
		got := taskOf(t, tx, planIssue, 1, "b")
		if got.State != TaskRunning || got.Place != first || got.StepWait != StepWaitJoin || got.JoinAttempt != 1 ||
			got.WaitedStart.StepWaitFrom != phase.Admitted || !got.WaitedStart.StartFirst ||
			got.StepWaitSince == nil || !got.StepWaitSince.Equal(planGivenAt) || got.PassedHead != "" || got.JoinedHead != "" {
			t.Fatalf("task b stands as %+v, want its original first join wait and no heads", got)
		}
	})
}

func TestPutTasksRequiresTheLastImplementationPassBeforeRecordingANewHead(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
		v, tasks, steps := startPlan(1)
		steps[1].Role, steps[1].Type = "coder", "implementation"
		steps = append(steps, PlanStep{Issue: planIssue, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: "review"})
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))

		first := TaskPlace{Kind: PlaceStep, Position: 1}
		early := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskRunning, Place: first, PassedHead: "implemented-a"}}
		if err := recordtest.PutTasks(ctx, tx, records, planGivenAt, early); err == nil || !strings.Contains(err.Error(), "(PassedHead)") {
			t.Fatalf("PutTasks of a new head at a's first implementation step = %v, want a refusal naming PassedHead", err)
		}
		if got := taskOf(t, tx, planIssue, 1, "a"); got.State != TaskWaiting || got.Place != (TaskPlace{}) || got.Branch != "" ||
			got.JoinAttempt != 0 || got.PassedHead != "" || got.JoinedHead != "" {
			t.Fatalf("task a after the refused pass stands as %+v, want it still waiting at no act with no branch or heads", got)
		}

		review := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskRunning,
			Place: TaskPlace{Kind: PlaceStep, Position: 3}, PassedHead: "implemented-a"}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, review))
		if got := taskOf(t, tx, planIssue, 1, "a"); got.PassedHead != "implemented-a" {
			t.Fatalf("task a at review has passed head %q, want implemented-a", got.PassedHead)
		}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, early))
		if got := taskOf(t, tx, planIssue, 1, "a"); got.State != TaskRunning || got.Place != first ||
			got.PassedHead != "implemented-a" || got.JoinedHead != "implemented-a" {
			t.Fatalf("task a on reentry stands as %+v, want it running at step 1 with both heads still at implemented-a", got)
		}
	})
}

func TestPutTasksKeepsTheImplementationHeadAfterTheFinalStepPasses(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	for _, staged := range []bool{false, true} {
		name := "fresh"
		if staged {
			name = "already at review"
		}
		t.Run(name, func(t *testing.T) {
			inTx(t, migratedStore(t), func(tx pgx.Tx) {
				must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
				v, tasks, steps := startPlan(1)
				last := TaskPlace{Kind: PlaceStep, Position: 2}
				tasks[1].Needs, tasks[2].Needs = []string{"a"}, []string{"b"}
				tasks[0].State, tasks[0].Place, tasks[0].PassedHead = TaskPassed, last, "head-a"
				tasks[1].State, tasks[1].Place, tasks[1].PassedHead, tasks[1].JoinedHead = TaskPassed, last, "implemented-b", "reviewed-b"
				if staged {
					tasks[1].State, tasks[1].JoinedHead = TaskRunning, ""
				}
				must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
				if staged {
					if got := taskOf(t, tx, planIssue, 1, "b"); got.State != TaskRunning || got.Place != last ||
						got.PassedHead != "implemented-b" || got.JoinedHead != "implemented-b" {
						t.Fatalf("task b before review stands as %+v, want it running with both heads at implemented-b", got)
					}
					passed := []PlanTask{{Issue: planIssue, Generation: 1, Task: "b", State: TaskPassed, Place: last,
						PassedHead: "implemented-b", JoinedHead: "reviewed-b"}}
					must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, passed))
				}
				got := taskOf(t, tx, planIssue, 1, "b")
				if got.State != TaskPassed || got.Place != last || got.PassedHead != "implemented-b" || got.JoinedHead != "reviewed-b" ||
					!reflect.DeepEqual(got.JoinedInputs, map[string]string{"a": "head-a"}) {
					t.Fatalf("task b stands as %+v, want it passed with implementation at implemented-b, review at reviewed-b, and input a at head-a", got)
				}
			})
		})
	}
}

func TestPutTasksRefusesALaterJoinedHeadBeforeTheFinalStep(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
		v, tasks, steps := startPlan(1)
		tasks[2].Needs = []string{"a", "b"}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))

		for _, joined := range []string{"reviewed-a", "implemented-a", ""} {
			early := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskPassed,
				Place: TaskPlace{Kind: PlaceStep, Position: 1}, PassedHead: "implemented-a", JoinedHead: joined}}
			if err := recordtest.PutTasks(ctx, tx, records, planGivenAt, early); err == nil || !strings.Contains(err.Error(), "(Place)") {
				t.Fatalf("PutTasks of a completed task at step 1 with joined head %q = %v, want it refused naming Place", joined, err)
			}
			if got := taskOf(t, tx, planIssue, 1, "a"); got.State != TaskWaiting || got.Branch != "" || got.PassedHead != "" || got.JoinedHead != "" {
				t.Fatalf("task a after the refused pass stands as %+v, want it still waiting without a branch or heads", got)
			}
		}

		completed := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskPassed,
			Place: TaskPlace{Kind: PlaceStep, Position: 2}, PassedHead: "implemented-a", JoinedHead: "reviewed-a"}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, completed))
		first := TaskPlace{Kind: PlaceStep, Position: 1}
		reentry := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskRunning, Place: first,
			PassedHead: "implemented-a", JoinedHead: "reviewed-a"}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, reentry))
		if got := taskOf(t, tx, planIssue, 1, "a"); got.State != TaskRunning || got.Place != first ||
			got.PassedHead != "implemented-a" || got.JoinedHead != "reviewed-a" {
			t.Fatalf("task a on reentry stands as %+v, want it running at step 1 with its two distinct heads", got)
		}
	})
}

func TestPutPlanCanRepresentAFinallyAttestedNonMergingTask(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
		v, tasks, steps := startPlan(1)
		tasks[2].Needs = []string{"a", "b"}
		last := TaskPlace{Kind: PlaceStep, Position: 2}
		tasks[1].State, tasks[1].Place, tasks[1].PassedHead = TaskDone, last, "head-b"
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))

		got := taskOf(t, tx, planIssue, 1, "b")
		if got.State != TaskDone || got.Place != last || got.PassedHead != "head-b" || got.JoinedHead != "head-b" {
			t.Fatalf("task b stands as %+v, want it done at its final step with both heads at head-b", got)
		}
		evidence, err := records.Attestations(ctx, tx, planIssue, 1)
		must(t, err)
		if len(evidence) != 0 {
			t.Fatalf("seeding the completed task created attestation evidence: %+v", evidence)
		}
	})
}

// recordtest.PutTasks takes tasks of a plan the store holds already where they stand: task a,
// which PutPlan started at its second step and its owner then stopped there, starts again at its
// first step through the store's one write of a start, as the daemon's start again does, on the
// branch its first start gave it.
func TestPutTasksStartsAStoppedTaskAgain(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		v, tasks, steps := startPlan(1)
		tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		must(t, records.StopTask(ctx, tx, tasks[0].ID, "the owner stopped it"))
		again := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, again))
		if got := taskOf(t, tx, planIssue, 1, "a"); got.State != TaskRunning || got.Place != (TaskPlace{Kind: PlaceStep, Position: 1}) || got.Branch != tasks[0].Branch {
			t.Fatalf("task a stands as %+v, want it running again at its first step on %s", got, tasks[0].Branch)
		}
	})
}

// recordtest.PutTasks takes a running task back to waiting at no act as the daemon's wait at no act
// moves it (workflow's waitAtNoAct), and stops it there where the test names it stopped at no act,
// as an owner's stop of a task back at no act does: task a, which PutPlan started at its second
// step, stands waiting, or stopped, at no act, on the branch its start gave it.
func TestPutTasksTakesARunningTaskBackToNoAct(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	for _, state := range []TaskState{TaskWaiting, TaskStopped} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			v, tasks, steps := startPlan(1)
			tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
			must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
			back := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: state}}
			if state == TaskStopped {
				back[0].StoppedReason = "the owner stopped it"
			}
			must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, back))
			if got := taskOf(t, tx, planIssue, 1, "a"); got.State != state || got.Place != (TaskPlace{}) || got.Branch != tasks[0].Branch {
				t.Fatalf("task a stands as %+v, want it %s at no act on %s", got, state, tasks[0].Branch)
			}
		})
	}
}

// In a run that takes task attestations the daemon's join end reads the passed heads of the task's
// needs (StoredPlan.JoinInputs) and writes them with the head the join left. Task c needs a and b,
// both passed with their heads. recordtest.PutPlan keeps c's join wait where the test asks for it;
// recordtest.PutTasks then takes c past it at its first step, ending the join, as the daemon never
// runs a step that still waits for its join, so c holds the head its join left and a's and b's
// passed heads. A test that names other inputs for the join is refused, naming them. A join whose
// merge GitHub refused as a conflict keeps only the inputs its head contains (the outbox's join,
// which drops each input the head does not hold), so there c names a's passed head alone, and
// never a head a did not pass; a join that merged everything may not leave one out. And a join
// ends only once each need has passed, as the daemon's join end joins again while one has not: c
// waits for its join, a goes back to its implementer's step, and the helper refuses to take c past
// its join.
func TestPutTasksEndsAJoinWithTheInputsItRead(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	seed := func(tx pgx.Tx) ([]PlanTask, []PlanStep, PlanVersion) {
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, planGivenAt, true))
		v, tasks, steps := startPlan(1)
		tasks[2].Needs = []string{"a", "b"}
		tasks[0].State, tasks[0].Place, tasks[0].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-a"
		tasks[1].State, tasks[1].Place, tasks[1].PassedHead = TaskPassed, TaskPlace{Kind: PlaceStep, Position: 2}, "head-b"
		return tasks, steps, v
	}
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].StepWait = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, StepWaitJoin
		tasks[2].WaitedStart = WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		past := []PlanTask{{Issue: planIssue, Generation: 1, Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}, JoinedHead: "joined-c"}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, past))
		want := map[string]string{"a": "head-a", "b": "head-b"}
		if got := taskOf(t, tx, planIssue, 1, "c"); got.StepWait != StepWaitNone || got.JoinedHead != "joined-c" || !reflect.DeepEqual(got.JoinedInputs, want) {
			t.Fatalf("task c stands as %+v, want its join ended at joined-c with the inputs %v", got, want)
		}
		past[0].JoinedInputs = map[string]string{}
		if err := recordtest.PutTasks(ctx, tx, records, planGivenAt, past); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutTasks of an already joined task with explicit empty inputs = %v, want it refused naming JoinedInputs", err)
		}
		past[0].JoinedInputs = nil
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, past))
		if got := taskOf(t, tx, planIssue, 1, "c"); !reflect.DeepEqual(got.JoinedInputs, map[string]string{"a": "head-a", "b": "head-b"}) {
			t.Fatalf("task c's inputs after an unspecified input map = %v, want a at head-a and b at head-b", got.JoinedInputs)
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
		tasks[2].JoinedInputs = map[string]string{"a": "another-head"}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutPlan of c's join with inputs its needs did not pass = %v, want it refused naming JoinedInputs", err)
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
		tasks[2].JoinConflicts, tasks[2].JoinedInputs = []string{"b"}, map[string]string{"a": "head-a"}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		want := map[string]string{"a": "head-a"}
		if got := taskOf(t, tx, planIssue, 1, "c"); !reflect.DeepEqual(got.JoinedInputs, want) {
			t.Fatalf("task c's conflicted join holds %v, want %v", got.JoinedInputs, want)
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
		tasks[2].JoinConflicts, tasks[2].JoinedInputs = []string{"b"}, map[string]string{"a": "another-head"}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutPlan of c's conflicted join naming a head a did not pass = %v, want it refused naming JoinedInputs", err)
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
		tasks[2].JoinConflicts, tasks[2].JoinedInputs = []string{"b"}, map[string]string{"unknown": ""}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutPlan of c's conflicted join naming an unknown input with an empty head = %v, want it refused naming JoinedInputs", err)
		}
	})
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
		tasks[2].JoinedInputs = map[string]string{"a": "head-a"}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutPlan of c's join that merged everything with b left out = %v, want it refused naming JoinedInputs", err)
		}
	})
	for _, unmerged := range []bool{false, true} {
		inTx(t, migratedStore(t), func(tx pgx.Tx) {
			tasks, steps, v := seed(tx)
			task := &tasks[2]
			task.State, task.Place, task.JoinedHead = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, "joined-c"
			task.JoinUnmerged, task.JoinedInputs = unmerged, map[string]string{}
			err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps)
			if !unmerged {
				if err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
					t.Fatalf("successful join that claims no inputs: %v; want a refusal naming JoinedInputs", err)
				}
				return
			}
			must(t, err)
			if got := taskOf(t, tx, planIssue, 1, "c"); !got.JoinUnmerged || len(got.JoinedInputs) != 0 {
				t.Fatalf("unmerged join stored %+v; want an unmerged result with no inputs", got)
			}
			past := []PlanTask{{Issue: planIssue, Generation: 1, Task: "c", State: TaskRunning,
				Place: TaskPlace{Kind: PlaceStep, Position: 1}, JoinedInputs: map[string]string{}}}
			must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, past))
		})
	}
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		tasks, steps, v := seed(tx)
		tasks[2].State, tasks[2].Place, tasks[2].StepWait = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 1}, StepWaitJoin
		tasks[2].WaitedStart = WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}
		must(t, recordtest.PutPlan(ctx, tx, records, v, tasks, steps))
		returned := []PlanTask{{Issue: planIssue, Generation: 1, Task: "a", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1},
			Counts: ReturnCounts{Pass: 1}}}
		must(t, recordtest.PutTasks(ctx, tx, records, planGivenAt, returned))
		past := []PlanTask{{Issue: planIssue, Generation: 1, Task: "c", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}, JoinedHead: "joined-c"}}
		if err := recordtest.PutTasks(ctx, tx, records, planGivenAt, past); err == nil || !strings.Contains(err.Error(), "(JoinedInputs)") {
			t.Fatalf("PutTasks of c past its join while its need a runs again = %v, want it refused naming JoinedInputs", err)
		}
	})
}
