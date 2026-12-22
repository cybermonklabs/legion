package record_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// heldPlanTasks puts version 1 of the plan of planIssue at generation 1: task a running at its
// second step, task b waiting, and task c running at its first step, each with the steps
// implementer and reviewer.
func heldPlanTasks(t *testing.T, tx pgx.Tx) {
	t.Helper()
	v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{
		{Issue: planIssue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: TaskWaiting},
		{Issue: planIssue, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
	}
	var steps []PlanStep
	for _, task := range tasks {
		steps = append(steps,
			PlanStep{Issue: planIssue, Generation: 1, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation"},
			PlanStep{Issue: planIssue, Generation: 1, Task: task.Task, Position: 2, Role: "reviewer", Type: "review"})
	}
	putPlan(t, tx, v, tasks, steps)
}

// refusedEach fails unless each write is refused, each in a transaction of its own so a refusal by
// the database leaves the next one a usable transaction. check names the constraint a write the
// database refuses must break ("" for a write the store refuses before it writes), and the
// refusal of a write the store refuses must name its task.
func refusedEach(t *testing.T, st *store.Store, writes []refusedWrite) {
	t.Helper()
	for _, write := range writes {
		err := store.Transact(context.Background(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return write.write(tx) })
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			t.Errorf("%s was written, want it refused", write.name)
		case write.check != "" && (!errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != write.check):
			t.Errorf("%s = %v, want the check %s to refuse it (23514)", write.name, err, write.check)
		case write.check == "" && !strings.Contains(err.Error(), "task "+write.task+" "):
			t.Errorf("%s = %v, want a refusal naming task %s", write.name, err, write.task)
		}
	}
}

// refusedWrite is one write refusedEach expects refused: its name in a failure, the task the
// store's refusal names, and the check the database refuses it by ("" for the store's refusal).
type refusedWrite struct {
	name, task, check string
	write             func(tx pgx.Tx) error
}

// A task is held where it stands, for the reason of its hold: a running task held as its owner
// escalated it keeps its place and reads held with that reason, and its release writes it running
// at the same place with no reason. A hold of a held task takes the new reason, as a failed claim
// its owner then escalates does, a stop of a held task ends the hold with it, and a move of a held
// task ends its hold's reason. A task that is not running or held, a hold for a stop's reason, a
// release of a task that is not held and a move into held are refused before anything is written,
// and the store itself refuses a hold reason on a task that is not held.
//
// The fault it catches is a hold or a release that moves the task (its control: a release that
// writes the task at the first place of its line, which fails on the place).
func TestAHeldTaskKeepsItsPlaceAndItsReason(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) { heldPlanTasks(t, tx) })
	second := TaskPlace{Kind: PlaceStep, Position: 2}
	refusedEach(t, st, []refusedWrite{
		{name: "a hold of a waiting task", task: "b", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "b").ID, HoldEscalated)
		}},
		{name: "a hold for the reason of a stop", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, HoldTaskStopped)
		}},
		{name: "a hold of a task the plan does not hold", task: "z", write: func(tx pgx.Tx) error {
			return NewStore().HoldTask(ctx, tx, removedTask(t, tx, planIssue, 1, "z"), "")
		}},
		{name: "a release of a running task", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().ReleaseTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID)
		}},
		{name: "a move into held", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, second, TaskHeld)
		}},
		{name: "a hold reason on a running task", check: "plan_tasks_hold_reason_held_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set hold_reason = 'escalated' where issue = $1 and task = 'a'`, planIssue)
			return err
		}},
	})

	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, HoldEscalated))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskHeld || a.Place != second || a.HoldReason != HoldEscalated {
			t.Fatalf("task a held as escalated reads %s at %+v for %q, want held at %+v for escalated", a.State, a.Place, a.HoldReason, second)
		}
		must(t, NewStore().ReleaseTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskRunning || a.Place != second || a.HoldReason != "" {
			t.Fatalf("task a released reads %s at %+v for %q, want running at %+v for none", a.State, a.Place, a.HoldReason, second)
		}
		must(t, NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, ""))
		must(t, NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, HoldEscalated))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskHeld || a.HoldReason != HoldEscalated {
			t.Fatalf("task a held for a failed claim, then escalated, reads %s for %q, want held for escalated", a.State, a.HoldReason)
		}
		must(t, NewStore().StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, "the owner stopped it"))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskStopped || a.Place != second || a.HoldReason != "" || a.StoppedReason != "the owner stopped it" {
			t.Fatalf("held task a stopped reads %s at %+v for %q, stopped for %q; want stopped at %+v, no hold reason, for the stop's reason",
				a.State, a.Place, a.HoldReason, a.StoppedReason, second)
		}

		must(t, NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "c").ID, HoldForChildren))
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "c").ID, second, TaskRunning))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskRunning || c.Place != second || c.HoldReason != "" {
			t.Fatalf("held task c moved reads %s at %+v for %q, want running at %+v with no hold reason", c.State, c.Place, c.HoldReason, second)
		}
	})
}

// The step at a running task's place waits for its agent since a moment, and the store keeps the
// two together: a wait names its moment, no wait names none, and a later wait takes its own moment.
// A move of the task ends its wait and why its step was started (PlanTask.StartReason), since both
// were of the place it moves from, and a stop ends its wait. A wait of a task that is not running,
// a wait with no moment, no wait with a moment, a wait of no kind and a wait of a task the plan does
// not hold are refused before anything is written, naming the task, and the store itself refuses a
// wait with no moment.
//
// The fault it catches is a move that leaves the wait of the step the task left, so the step it
// moves to would read as one that waits (its control: the move without its end of the wait, under
// which task a still waits at step 1).
func TestAStepWaitIsWrittenWithItsMomentAndAMoveEndsIt(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) { heldPlanTasks(t, tx) })
	t0, t1 := planGivenAt.Add(time.Minute), planGivenAt.Add(2*time.Minute)
	refusedEach(t, st, []refusedWrite{
		{name: "a wait of a waiting task", task: "b", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "b", StepWaitAgent, &t0)
		}},
		{name: "a wait with no moment", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, nil)
		}},
		{name: "no wait with a moment", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitNone, &t0)
		}},
		{name: "a wait of no kind", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWait("review"), &t0)
		}},
		{name: "a wait of a task the plan does not hold", task: "z", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "z", StepWaitAgent, &t0)
		}},
		{name: "a wait for the agent with no moment", check: "plan_tasks_step_wait_since_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set step_wait = 'agent' where issue = $1 and task = 'a'`, planIssue)
			return err
		}},
	})

	waits := func(tx pgx.Tx, task string, want StepWait, since *time.Time) {
		t.Helper()
		got := taskOf(t, tx, planIssue, 1, task)
		if got.StepWait != want || (got.StepWaitSince == nil) != (since == nil) || (since != nil && !got.StepWaitSince.Equal(*since)) {
			t.Fatalf("the step of task %s waits for %q since %v, want %q since %v", task, got.StepWait, got.StepWaitSince, want, since)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &t0))
		waits(tx, "a", StepWaitAgent, &t0)
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &t1))
		waits(tx, "a", StepWaitAgent, &t1)
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitNone, nil))
		waits(tx, "a", StepWaitNone, nil)

		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &t1))
		_, err := tx.Exec(ctx, `update plan_tasks set start_reason = 'the reviewer sent the work back' where issue = $1 and task = 'a'`, planIssue)
		must(t, err)
		if a := taskOf(t, tx, planIssue, 1, "a"); a.StartReason != "the reviewer sent the work back" {
			t.Fatalf("task a's step was started for %q, want the reason its row holds", a.StartReason)
		}
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		waits(tx, "a", StepWaitNone, nil)
		if a := taskOf(t, tx, planIssue, 1, "a"); a.StartReason != "" {
			t.Fatalf("task a moved reads its step started for %q, want no reason: the move back's reason was of the place it left", a.StartReason)
		}

		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAgent, &t0))
		must(t, NewStore().StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "c").ID, "the owner stopped it"))
		waits(tx, "c", StepWaitNone, nil)
	})
}

// A passed task waits for the verifying of another task (StepWaitVerifying), since a moment, and
// the move that rejoins it ends that wait; a running task's step waits for that verifying in place
// of its attestation, and the settle that finds no task verifying gives it its attestation wait
// back; a passed task waits for nothing else. The fault it catches is a record that refuses the
// core's verifying wait (the check on plan_tasks.step_wait, or a running-only or passed-only write),
// so the apply that saves it fails; its control is the agent wait of the passed task, refused.
func TestAHeldTaskWaitsForAVerifyingAndItsRejoinOrReleaseEndsIt(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskPassed))
	})
	t0 := planGivenAt.Add(time.Minute)
	refusedEach(t, st, []refusedWrite{
		{name: "an agent wait of a passed task", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &t0)
		}},
		{name: "an attestation wait of a passed task", task: "a", write: func(tx pgx.Tx) error {
			return NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAttestation, &t0)
		}},
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "a", StepWait("verifying"), &t0))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.State != TaskPassed || a.StepWait != "verifying" || a.StepWaitSince == nil ||
			!a.StepWaitSince.Equal(t0) {
			t.Fatalf("passed task a waits for %q since %v in state %s, want the verifying since %v", a.StepWait, a.StepWaitSince, a.State, t0)
		}
		must(t, NewStore().MoveTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 2}, TaskRunning))
		if a := taskOf(t, tx, planIssue, 1, "a"); a.StepWait != StepWaitNone || a.StepWaitSince != nil {
			t.Fatalf("task a rejoined still waits for %q since %v, want no wait", a.StepWait, a.StepWaitSince)
		}

		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAttestation, &t0))
		t1 := t0.Add(time.Minute)
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWait("verifying"), &t1))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskRunning || c.StepWait != "verifying" || c.StepWaitSince == nil ||
			!c.StepWaitSince.Equal(t1) {
			t.Fatalf("running task c waits for %q since %v in state %s, want the verifying since %v", c.StepWait, c.StepWaitSince, c.State, t1)
		}
		t2 := t1.Add(time.Minute)
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAttestation, &t2))
		if c := taskOf(t, tx, planIssue, 1, "c"); c.State != TaskRunning || c.StepWait != StepWaitAttestation {
			t.Fatalf("running task c released from the verifying waits for %q in state %s, want its attestation", c.StepWait, c.State)
		}
	})
}

// The step that has waited longest for its agent is the one the agent goes to next: of the steps
// of running tasks that wait for agent k, the one whose wait began first, and of two that began at
// one moment the first in task id order. Tasks x and y each have a step of agent k, which waits
// since t2 and t1: the first of AgentWaiters whose agent is k is y; once y waits no more, x; with
// x and y both waiting since t2, x. A step of another agent (m, since t0) and a step that waited
// for k before its task was stopped (v, since t0) are never k's answer, and with no step left
// waiting for k the answer is "". The agent of a step is read as a running step's is, at the task's
// place (stepOfRow): u stands
// at its second step, the tester's, so its wait is the tester's and not the agent of its first
// step. The store itself refuses a wait for the agent with no moment.
//
// The fault it catches is a freed agent that goes to a step other than the one that waited longest
// for it (its control: the read ordered by task id alone, which answers x).
func TestTheStepThatWaitedLongestForItsAgentIsNext(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	t0 := planGivenAt.Add(time.Minute)
	t1, t2 := t0.Add(time.Minute), t0.Add(2*time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, task := range []struct {
			id    string
			agent claim.Agent
		}{{"m", "m"}, {"v", "k"}, {"x", "k"}, {"y", "k"}} {
			tasks = append(tasks, PlanTask{Issue: planIssue, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
				State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
			steps = append(steps, PlanStep{Issue: planIssue, Generation: 1, Task: task.id, Position: 1, Role: "implementer", Type: "implementation",
				AgentKey: string(task.agent), Agent: task.agent})
		}
		tasks = append(tasks, PlanTask{Issue: planIssue, Generation: 1, Task: "u", PlanVersion: 1, BlockText: "Do u.",
			State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}})
		steps = append(steps,
			PlanStep{Issue: planIssue, Generation: 1, Task: "u", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			PlanStep{Issue: planIssue, Generation: 1, Task: "u", Position: 2, Role: "tester", Type: "testing", Agent: "tester"})
		putPlan(t, tx, v, tasks, steps)
	})
	refusedEach(t, st, []refusedWrite{
		{name: "a wait for the agent with no moment", check: "plan_tasks_step_wait_since_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set step_wait = 'agent' where issue = $1 and task = 'x'`, planIssue)
			return err
		}},
	})

	next := func(tx pgx.Tx, agent claim.Agent, want string) {
		t.Helper()
		waiters, err := NewStore().AgentWaiters(ctx, tx, planIssue, 1)
		if err != nil {
			t.Fatalf("the steps that wait for their agent: %v", err)
		}
		got := ""
		if at := slices.IndexFunc(waiters, func(step RunningStep) bool { return step.Agent == agent }); at >= 0 {
			got = waiters[at].Task
		}
		if got != want {
			t.Fatalf("the step that waited longest for agent %s is task %q's, want task %q's", agent, got, want)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		next(tx, "k", "")
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "v", StepWaitAgent, &t0))
		must(t, NewStore().StopTask(ctx, tx, taskOf(t, tx, planIssue, 1, "v").ID, "the owner stopped it"))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "m", StepWaitAgent, &t0))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "x", StepWaitAgent, &t2))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "y", StepWaitAgent, &t1))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "u", StepWaitAgent, &t1))
		next(tx, "k", "y")
		next(tx, "m", "m")
		next(tx, "tester", "u")
		next(tx, "implementer", "")
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "y", StepWaitNone, nil))
		next(tx, "k", "x")
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "y", StepWaitAgent, &t2))
		next(tx, "k", "x")
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "x", StepWaitNone, nil))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "y", StepWaitNone, nil))
		next(tx, "k", "")
	})
}

// A hand-over that carries its run copies each task's hold with the rest of where it stands, since
// the run goes on there, but no step's wait for its agent: that wait is the workflow core's, of the
// generation that opened it, and the new generation's start is handed to the core again. The copy
// that starts the plan from its start holds no task and has no step wait.
//
// The faults it catches are a carried hold lost, and a carried wait for an agent with the start it
// kept, which the core holds no obligation of, so its step would wait for good (its control: the
// carried copy without the update that ends a wait for an agent, under which task c's wait and its
// reason are carried).
func TestACarriedPlanKeepsEachTasksHoldAndNoWaitForAnAgent(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	t0 := planGivenAt.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, NewStore().HoldTask(ctx, tx, taskOf(t, tx, planIssue, 1, "a").ID, HoldEscalated))
		must(t, NewStore().SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitAgent, &t0))
		must(t, NewStore().KeepWaitedStart(ctx, tx, planIssue, 1, "c", WaitedStart{StepWaitFrom: "implementing", StartReason: "the owner sends it back",
			AgentWaitEffect: 7}))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))

		if a := taskOf(t, tx, planIssue, 2, "a"); a.State != TaskHeld || a.HoldReason != HoldEscalated || a.Place != (TaskPlace{Kind: PlaceStep, Position: 2}) {
			t.Fatalf("held task a carried reads %s at %+v for %q, want held at step 2 for escalated", a.State, a.Place, a.HoldReason)
		}
		if c := taskOf(t, tx, planIssue, 1, "c"); c.StepWait != StepWaitAgent || c.StartReason != "the owner sends it back" {
			t.Fatalf("task c at generation 1 waits for %q with the reason %q, want its agent with the reason it kept", c.StepWait, c.StartReason)
		}
		if c := taskOf(t, tx, planIssue, 2, "c"); c.State != TaskRunning || c.Place != (TaskPlace{Kind: PlaceStep, Position: 1}) ||
			c.StepWait != StepWaitNone || c.StepWaitSince != nil || c.WaitedStart != (WaitedStart{}) {
			t.Fatalf("task c carried reads %s at %+v, waiting for %q since %v and keeping %+v; want running at step 1 with no wait and no kept start",
				c.State, c.Place, c.StepWait, c.StepWaitSince, c.WaitedStart)
		}
		for _, task := range []string{"a", "b", "c"} {
			if got := taskOf(t, tx, planIssue, 3, task); got.State != TaskWaiting || got.HoldReason != "" || got.StepWait != StepWaitNone || got.StepWaitSince != nil {
				t.Fatalf("task %s copied from its start reads %s for %q, waiting for %q since %v; want waiting with no hold and no step wait",
					task, got.State, got.HoldReason, got.StepWait, got.StepWaitSince)
			}
		}
	})
}

// A step that waits for its agent is no running step: nothing of it has started. Tasks x and y
// stand at their first step, whose agent is k, and z at its second, the reviewer r's; y's step
// waits for k, which runs x's. The issue's own read (Issue.Running) and the read of its running
// steps alone (RunningSteps) hold x's step and z's and not y's, so x's step is the one step of k.
// Once y's wait ends, its step is among the running steps again, in task id order.
//
// The fault it catches is a read of the running steps that keeps a step that waits, which would
// give the agent two steps (its control: pods.RunningColumn without its condition on the wait,
// under which y's step is read).
func TestAStepThatWaitsForItsAgentIsNoRunningStep(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	t0 := planGivenAt.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, task := range []struct {
			id       string
			position int
		}{{"x", 1}, {"y", 1}, {"z", 2}} {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
				State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: task.position}})
			steps = append(steps,
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: "implementer", Type: "implementation",
					AgentKey: "k", Agent: "k"},
				PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 2, Role: "reviewer", Type: "review",
					AgentKey: "r", Agent: "r"})
		}
		putPlan(t, tx, v, tasks, steps)
		seedAt(t, tx, issue, phase.Implementing)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "y", StepWaitAgent, &t0))
	})

	// k and r are keys, and a keyed agent runs on its own named claim (PlaceAgents' claimAgent),
	// which the step's second name, RunsAsAgent, names: the key's name, here the plan's name too.
	stepOf := func(task string, position int, role claim.Role, p phase.Phase, agent claim.Agent) RunningStep {
		place := TaskPlace{Kind: PlaceStep, Position: position}
		return RunningStep{Task: task, Place: place, At: place, Role: role, Phase: p, Agent: agent, RunsAsAgent: agent}
	}
	x := stepOf("x", 1, claim.RoleImplementer, phase.Implementing, "k")
	y := stepOf("y", 1, claim.RoleImplementer, phase.Implementing, "k")
	z := stepOf("z", 2, claim.RoleReviewer, phase.Reviewing, "r")
	reads := func(want []RunningStep) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			read, err := records.Issue(ctx, tx, issue.Key)
			must(t, err)
			if !reflect.DeepEqual(read.Running, want) {
				t.Fatalf("%s reads the running steps %+v, want %+v", issue.Key, read.Running, want)
			}
			alone, err := records.RunningSteps(ctx, tx, *read, PhaseCopy{Phase: read.Phase, Hold: read.Hold})
			must(t, err)
			if !reflect.DeepEqual(alone, want) {
				t.Fatalf("RunningSteps of %s = %+v, want %+v", issue.Key, alone, want)
			}
		})
	}
	reads([]RunningStep{x, z})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "y", StepWaitNone, nil))
	})
	reads([]RunningStep{x, y, z})
}

func TestRunningStepsOmitsTheChildrenWaitOwner(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	issue.Generation = 1
	stands := PhaseCopy{Phase: phase.Implementing}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		seedAt(t, tx, issue, phase.Implementing)
	})
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.Issue(ctx, tx, issue.Key)
		must(t, err)
		run, err := records.RunningSteps(ctx, tx, *read, stands)
		must(t, err)
		tasks := func(steps []RunningStep) []string {
			ids := make([]string, len(steps))
			for i, step := range steps {
				ids[i] = step.Task
			}
			return ids
		}
		if got := tasks(run); !slices.Equal(got, []string{"a", "c"}) {
			t.Fatalf("running before the wait = %v, want [a c]", got)
		}
		waiting := *read
		waiting.ChildrenWait = &ChildrenWait{Owner: taskOf(t, tx, issue.Key, issue.Generation, "a").ID, Start: phase.Reviewing}
		run, err = records.RunningSteps(ctx, tx, waiting, stands)
		must(t, err)
		if got := tasks(run); !slices.Equal(got, []string{"c"}) {
			t.Fatalf("running while a waits for its children = %v, want [c]", got)
		}
	})
}

// An issue's running steps come in byte order of their task ids (pods.RunningColumn), the order
// of the workflow core's copy, whose occupants of the running agents (the loader's
// RunningAgents, from RunningSteps) are in strictly ascending task order by its compare on String
// (the copy's RunningSnapshot). Tasks ab and a-c both run their first step: a-c
// comes first, as '-' is below 'b'; the database's own collation, en_US, sorts ab first, since it
// reads past the hyphen.
//
// The fault it catches is a read in the database's collation (its control: RunningColumn ordered
// by t.task alone, under which ab reads first).
func TestTheRunningStepsComeInByteOrderOfTheirTasks(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, id := range []string{"ab", "a-c"} {
			tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".",
				State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
			steps = append(steps, PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer",
				Type: "implementation", AgentKey: "k" + id, Agent: claim.Agent("k" + id)})
		}
		putPlan(t, tx, v, tasks, steps)
		seedAt(t, tx, issue, phase.Implementing)
	})
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.Issue(ctx, tx, issue.Key)
		must(t, err)
		running, err := records.RunningSteps(ctx, tx, *read, PhaseCopy{Phase: read.Phase, Hold: read.Hold})
		must(t, err)
		var order []string
		for _, step := range running {
			order = append(order, step.Task)
		}
		if want := []string{"a-c", "ab"}; !slices.Equal(order, want) {
			t.Fatalf("the running steps of %s are of the tasks %v, want %v: byte order", issue.Key, order, want)
		}
	})
}
