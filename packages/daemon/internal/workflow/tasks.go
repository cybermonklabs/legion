package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// needsDone says whether each task that task needs is done in stored, the plan of its run. A need
// the plan does not hold is never done: a later version that removes a task another needs is
// refused (plan.Validate).
func needsDone(stored *record.StoredPlan, task record.PlanTask) bool {
	for _, need := range task.Needs {
		if row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone {
			return false
		}
	}
	return true
}

// lastToFinish says whether the end of s's task ends the issue. Every other task in the
// current plan must be done or left. A run with no plan rows has only the issue's own walk.
func (e *Engine) lastToFinish(ctx context.Context, tx pgx.Tx, s TaskScope) (bool, error) {
	if s.plan == nil {
		return true, nil
	}
	stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, err
	}
	return otherTasksFinished(stored, s.walk.Task), nil
}

func otherTasksFinished(stored *record.StoredPlan, task string) bool {
	return stored == nil || !slices.ContainsFunc(stored.Tasks, func(row record.PlanTask) bool {
		return row.Task != task && row.State != record.TaskDone && row.State != record.TaskLeft
	})
}

// acceptsIssue says whether s's retro follows every task's working steps. Each other task
// must be done, left, or at its retro or merge. A held or stopped task at a step still has
// work to do. With no plan rows there is only the issue's own retro.
func acceptsIssue(s TaskScope) bool {
	return s.plan == nil || !slices.ContainsFunc(s.plan.Tasks, func(row record.PlanTask) bool {
		return row.Task != s.walk.Task && !pastWorkingSteps(row.State, row.Place)
	})
}

func pastWorkingSteps(state record.TaskState, place record.TaskPlace) bool {
	return state == record.TaskDone || state == record.TaskLeft ||
		place.Kind == record.PlaceRetro || place.Kind == record.PlaceMerge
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
// each move of a task to done (transition, on that move's trigger), and after each version of the
// plan taken once the work started (afterVersion, on none). No setting bounds how many tasks run at
// one time: the plan bounds it with each task's needs, so tasks that need nothing of each other
// start in one transaction.
//
// Each start gives its task its branch first (startTaskCopy), as the first step of a plan of one
// always gave it before its move, and then does what the move out of admitted does (transition): a
// first step whose role the deployment no longer defines starts no role, and the task stops where
// it stands (stopLostRole); else the task arrives at its first step, running (arrive: the Dispatch
// status of the phase its tasks then put the issue in, the move, the issue's write, its movement and
// the run's start), the step's role is started (start, which starts the owner's acceptance under the
// agent its step names where that is the first step), the reconcile of the tree's news is queued
// (queueMovedNews), and the merge forward follows the start (mergeForwardOnEntry). The guard of an
// open Dispatch child does not reach a start out of admitted (childrenHolding), so none is read,
// and no start names a pull request, as the move out of admitted never named one.
//
// At the gate's opening the run's plan node is written once, after the first task's status and
// before its start (writePlanOn), and the architect is told the gate's opening once, after that
// start (noticeFor), so the rows read status, node, start, notice for every plan, as the one task
// of a plan of one always wrote them; a gate that starts no task writes neither, as the move of a
// plan of one into a lost role never did. Each task's scope is read on stored as the writes before
// it left it (TaskScope.plan), so a ready start reads the plan twice: where the start gives the
// task its branch (startTaskCopy) and where it writes the issue and its status (arrive's
// tasksStanding).
func (e *Engine) startReady(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, trigger TriggerKind) error {
	if stored == nil {
		return nil
	}
	var ready []string
	for _, row := range stored.Tasks {
		if row.State == record.TaskWaiting && needsDone(stored, row) {
			ready = append(ready, row.Task)
		}
	}
	// opening holds until the first task the gate's opening starts has written the plan node and
	// the notice, each once.
	opening := trigger == TriggerGateOpened
	first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	written := issue
	for _, id := range ready {
		s, ok := scopeOn(written, stored, id)
		if !ok {
			return fmt.Errorf("start task %s of %s: its plan holds no such task", id, issue.Key)
		}
		if err := e.startTaskCopy(ctx, tx, &s); err != nil {
			return err
		}
		steps := s.walk.steps()
		if len(steps) == 0 {
			return fmt.Errorf("start task %s of %s: its line %v holds no first step", id, issue.Key, s.walk.Line)
		}
		if lost, ok := s.walk.lostAt(first, e.cfg.Deployment); ok {
			refusal, err := e.stopLostRole(ctx, tx, s, lost, stepStopped)
			if err == nil && refusal != nil {
				err = fmt.Errorf("stop task %s of %s at its lost role: %s", id, issue.Key, refusal.Message)
			}
			if err != nil {
				return err
			}
			// The stop wrote the issue and the task: the next task reads both again.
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
			continue
		}
		from, moved, err := e.arrive(ctx, tx, &s, trigger, steps[0], first, nil, record.PhaseRow{}, nil, "")
		if err != nil {
			return err
		}
		written, stored = moved, s.plan
		role := s.walk.RoleAt(first)
		if err := e.clearHandoff(ctx, tx, issue.Key, role); err != nil {
			return err
		}
		if opening {
			if err := e.writePlanOn(ctx, tx, s.issue, s.walk); err != nil {
				return err
			}
		}
		// The first start of a task names no pull request, as the move out of admitted never named
		// one, and no report or reason.
		if err := e.start(ctx, tx, s, role, stepStart{from: from}); err != nil {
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
