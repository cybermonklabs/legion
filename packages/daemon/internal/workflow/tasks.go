package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func needsDone(stored *record.StoredPlan, task record.PlanTask) bool {
	if stored.TaskAttestations {
		_, ready := stored.JoinInputs(task.Task)
		return ready
	}
	for _, need := range task.Needs {
		row, ok := stored.TaskOf(need)
		if !ok || row.State != record.TaskDone {
			return false
		}
		if stored.RequiresMergedNeed(task.Task, need) && row.Place.Kind != record.PlaceMerge {
			return false
		}
	}
	return true
}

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
	if issue.OwnState == record.IssueVerifying {
		verifies, err := e.coreEvents.TaskVerifies(ctx, tx, issue.Key)
		if err != nil || verifies {
			return err
		}
	}
	opening := trigger == TriggerGateOpened
	carried, err := e.carriedByChange(ctx, tx, trigger, issue)
	if err != nil {
		return err
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	written := issue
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
		added, err := e.addImplementer(ctx, tx, written, stored, id)
		if err != nil {
			return err
		}
		if added {
			if err := readAgain(); err != nil {
				return err
			}
		}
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
		row, _ := stored.TaskOf(id)
		begun := row.WaitedStart
		if begun.StepWaitFrom == "" && !begun.StartFirst && !begun.StartMovedBack &&
			begun.StartReport == "" && begun.StartTask == "" && !begun.StartPull.Known {
			begun.StartReason = withChangeReasons(withCarried(begun.StartReason, carriedForTask(open, s.issue, id)), carried)
			begun.StartFirst = true
		}
		if trigger != TriggerGateOpened {
			holding, err := e.childrenHoldingTaskStart(ctx, tx, s, steps[0])
			if err != nil {
				return err
			}
			if len(holding) > 0 {
				if err := e.holdFirstStep(ctx, tx, s, steps[0], cause, holding, begun); err != nil {
					return err
				}
				if err := readAgain(); err != nil {
					return err
				}
				continue
			}
		}
		from, moved, err := e.arrive(ctx, tx, &s, trigger, steps[0], firstPlace, record.PhaseRow{}, nil, "")
		if err != nil {
			return err
		}
		written, stored = moved, s.plan
		role := s.walk.endingRole(steps[0])
		if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
			return err
		}
		if opening {
			if err := e.writePlanOn(ctx, tx, s.issue, stored); err != nil {
				return err
			}
		}
		if begun.StepWaitFrom == "" {
			begun.StepWaitFrom = from
		}
		if err := e.startWaited(ctx, tx, s, role, begun, startMarks{}); err != nil {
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
		if err := e.pullRequestOnEntry(ctx, tx, s); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) holdFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, first phase.Phase, cause string, open []record.OpenChild,
	begun record.WaitedStart) error {
	from := s.at()
	moved := s
	if err := e.moveTask(ctx, tx, &moved, first, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
	}
	pull, err := e.waitedPull(ctx, tx, moved, begun)
	if err != nil {
		return err
	}
	pull, err = e.resolvedFirst(ctx, tx, moved, pull)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, moved, nil, pull)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task's first step waits on the issue's open Dispatch children", "issue", s.issue.Key, "tree", s.issue.Tree,
		"task", s.walk.Task, "holds", first, "cause", cause)
	waiting := s
	waiting.walk = moved.walk
	return e.awaitChildren(ctx, tx, waiting, from, childrenHold{Start: first, Task: startTaskOf(begun, moved.issue, at), TaskPull: pull.snapshot(),
		Cause: cause, Open: open, Readmission: begun.Readmission})
}
