package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// needsDone says whether each need finished its own steps. Runs admitted before attestation
// retain the earlier rule, which requires final done.
func needsDone(stored *record.StoredPlan, task record.PlanTask) bool {
	for _, need := range task.Needs {
		if row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone && !(stored.TaskAttestations && row.State == record.TaskPassed) {
			return false
		}
	}
	return true
}

// tasksWaitingOn is each task of stored, the plan of a run, that needs task, directly or through
// other tasks, and is neither done nor left, in task id order: the tasks a stop of task holds,
// while each other task goes on (taskStopped). None for no plan.
func tasksWaitingOn(stored *record.StoredPlan, task string) []string {
	if stored == nil {
		return nil
	}
	needing := map[string]bool{task: true}
	for grew := true; grew; {
		grew = false
		for _, row := range stored.Tasks {
			if !needing[row.Task] && slices.ContainsFunc(row.Needs, func(need string) bool { return needing[need] }) {
				needing[row.Task], grew = true, true
			}
		}
	}
	var waiting []string
	for _, row := range stored.Tasks {
		if row.Task != task && needing[row.Task] && row.State != record.TaskDone && row.State != record.TaskLeft {
			waiting = append(waiting, row.Task)
		}
	}
	return waiting
}

// startReady is the one place a task of a plan starts at its first step, whatever the plan's count
// of tasks, in the caller's transaction, on stored, the plan of issue's run as the caller read it
// (nil for none, which starts nothing). It starts each task that waits and each of whose needs is
// done, in task id order. It runs at the gate's opening (gateOpened, trigger TriggerGateOpened), at
// each move of a task to done (transition, on that move's trigger, and StartReady, after the
// workflow core's move of a task past its last step), and after each version of the
// plan taken once the work started (afterVersion, on none). cause is what made the tasks ready:
// the task that passed its last step, or the version. No setting bounds how many tasks run at one
// time: the plan bounds it with
// each task's needs, so tasks that need nothing of each other start in one transaction.
//
// Each start gives its task its branch first (startTaskCopy), and then does what the move out of
// admitted does (transition): the task arrives at its first step, running (arrive: the Dispatch
// status of the phase its tasks then put the issue in, the move, the issue's write, its movement
// and the run's start), the step's role is started (start,
// which starts the owner's acceptance under the agent its step names where that is the first
// step), the reconcile of the tree's news is queued (queueMovedNews), and the merge forward
// follows the start (mergeForwardOnEntry). No start names a pull request, as the move out of
// admitted names none. A task whose first step names a role the engine's deployment no longer
// defines starts nothing: it stops at no act, naming the step (stopLostRole), as a move into such a
// step stops its task (transition), and the next task reads the issue that stop wrote.
//
// At the gate's opening the run's plan node is written once, after the first task's status and
// before its start (writePlanOn), holding each task of the plan as that start left it (walksOf),
// and the architect is told the gate's opening once, after that start (noticeFor), so the rows
// read status, node, start, notice for every plan; a gate that starts no task writes neither.
// Each task's scope is read on stored as the writes before it left it (TaskScope.plan), so a ready
// start reads the plan twice: where the start gives the task its branch (startTaskCopy) and where
// it writes the issue and its status (arrive's tasksStanding).
//
// At the gate's opening of a next change, each task's first start names each reason the change
// carries, whatever its kind (carriedByChange, withChangeReasons, D7), as transition's start names
// them on a run with no plan rows. Every first start names the reason its own task kept while
// waiting at no act (waitAtNoAct), and the reported defects the generation carries for that task
// from a return (carriedForTask, withCarried), read from the record: a restart that waited for
// unfinished needs, and a later restart after a stop of the waiting task, both name them. A sibling
// names none, and the gate's opening names none twice, since the change's carry names no task.
func (e *Engine) startReady(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, trigger TriggerKind, cause string) error {
	if stored == nil {
		return nil
	}
	var ready []string
	for _, row := range stored.Tasks {
		if row.State == record.TaskWaiting && needsDone(stored, row) {
			ready = append(ready, row.Task)
		}
	}
	if len(ready) == 0 {
		return nil
	}
	// opening holds until the first task the gate's opening starts has written the plan node and
	// the notice, each once.
	opening := trigger == TriggerGateOpened
	carried, err := e.carriedByChange(ctx, tx, trigger, issue)
	if err != nil {
		return err
	}
	// No start below writes a carry of another ready task (carryReturn carries for the task it
	// returns), so one read serves every task's list.
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	written := issue
	// readAgain reads the issue and the plan again after a write of a task that wrote the issue
	// too, the stop of a task whose first step's role is lost, so the next task reads both as written.
	readAgain := func() error {
		now, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if now == nil {
			return fmt.Errorf("start the tasks of %s: the issue is no longer recorded", issue.Key)
		}
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		written = *now
		return nil
	}
	for _, id := range ready {
		s, ok := scopeOn(written, stored, id)
		if !ok {
			return fmt.Errorf("start task %s of %s: its plan holds no such task", id, issue.Key)
		}
		firstPlace := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if lost, ok := s.walk.lostAt(firstPlace, e.cfg.Deployment); ok {
			if err := e.stopLostRole(ctx, tx, s, lost, stepStopped); err != nil {
				return err
			}
			if err := readAgain(); err != nil {
				return err
			}
			continue
		}
		if err := e.startTaskCopy(ctx, tx, &s); err != nil {
			return err
		}
		steps := s.walk.steps()
		if len(steps) == 0 {
			return fmt.Errorf("start task %s of %s: its line %v holds no first step", id, issue.Key, s.walk.Line)
		}
		// The reason and person's re-admission this task kept at no act (waitAtNoAct), read before
		// its arrival moves it to its first step and clears them.
		var startReason string
		var readmission *record.Readmission
		if row, ok := stored.TaskOf(id); ok {
			startReason = row.StartReason
			readmission = row.Readmission
		}
		startReason = withChangeReasons(withCarried(startReason, carriedForTask(open, s.issue, id)), carried)
		from, moved, err := e.arrive(ctx, tx, &s, trigger, steps[0], firstPlace, nil, record.PhaseRow{}, nil, "")
		if err != nil {
			return err
		}
		written, stored = moved, s.plan
		// The role the start starts, read after arrive, on the walk moveTask moved to the task's
		// first step: the role that step names (Walk.endingRole), at step a role the deployment
		// defines, as transition reads the role it starts.
		role := s.walk.endingRole(steps[0])
		if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
			return err
		}
		if opening {
			if err := e.writePlanOn(ctx, tx, s.issue, walksOf(s.issue.Key, stored)); err != nil {
				return err
			}
		}
		// The first start of a task names no pull request, as the move out of admitted never named
		// one, and no report (firstStartPull), though its step's record still starts at the task's
		// head. Its reason names the change and the defects carried for this task.
		if err := e.start(ctx, tx, s, role, record.WaitedStart{StepWaitFrom: from, StartReason: startReason, Readmission: readmission}, firstStartPull); err != nil {
			return err
		}
		if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
			return err
		}
		if opening {
			if err := e.notice(ctx, tx, issue.Key, noticeFor(TriggerGateOpened, s.issue, from, steps[0], record.PhaseRow{}, "", "")); err != nil {
				return err
			}
			opening = false
		}
		if err := e.mergeForwardOnEntry(ctx, tx, s); err != nil {
			return err
		}
	}
	return nil
}
