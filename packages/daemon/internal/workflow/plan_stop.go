package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) stopTask(ctx context.Context, tx pgx.Tx, s TaskScope, why, said string, end StepEnd, held bool) (*intake.Refusal, error) {
	if refusal := stopRefusal(s); refusal != nil {
		return refusal, nil
	}
	if !s.walk.Stored {
		if err := e.planFirstStep(ctx, tx, s.issue); err != nil {
			return nil, err
		}
		var err error
		if s, err = e.scopeOf(ctx, tx, s.issue, s.walk.Task); err != nil {
			return nil, err
		}
	}
	passed := s.walk.State == record.TaskPassed
	from, waited := s.standsAt(), s.walk.Wait
	if passed {
		from = s.workPhase()
	}
	step, inStep := standingStep(s)
	if inStep && !passed {
		if err := e.nameEnd(ctx, s.issue, step, end); err != nil {
			return nil, err
		}
	}
	endStopped := func() error {
		if !inStep || passed {
			return nil
		}
		return e.endStoppedRun(ctx, tx, s, step)
	}
	if s.placedAt() != from {
		place, ok := s.walk.PlaceOf(from)
		if !ok {
			return nil, fmt.Errorf("stop task %s of %s: its line %v holds no place of %s", s.walk.Task, s.issue.Key, s.walk.Line, from)
		}
		if err := e.moveTask(ctx, tx, &s, from, place, record.TaskRunning); err != nil {
			return nil, err
		}
	}
	if waited == record.StepWaitAttestation {
		if err := e.dropDismissedDecisions(ctx, tx, s); err != nil {
			return nil, err
		}
	}
	if err := e.store.StopTask(ctx, tx, s.taskID, why); err != nil {
		return nil, err
	}
	stood, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if stood == nil {
		return nil, fmt.Errorf("stop task %s of %s: the record holds no such issue", s.walk.Task, s.issue.Key)
	}
	left := stood.Phase
	s.walk.State, s.walk.StoppedReason, s.walk.Wait, s.walk.WaitSince = record.TaskStopped, why, record.StepWaitNone, nil
	written, err := e.putScope(ctx, tx, &s)
	if err != nil {
		return nil, err
	}
	issue, w := s.issue, s.walk
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return nil, err
	}
	if heldAsWritten(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return nil, err
		}
	}
	e.logOnCommit(ctx, "workflow: a task is stopped", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "reason", why,
		"wait", waited)
	if waited != record.StepWaitNone || passed || held {
		return nil, endStopped()
	}
	role, err := StoppedStepRole(ctx, e.store, tx, issue, w.Task)
	if err != nil || role == "" {
		if err != nil {
			return nil, err
		}
		return nil, endStopped()
	}
	named, err := e.taskWorkerNamed(ctx, tx, s, role)
	if err != nil {
		return nil, err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.Generation, Reason: said}); err != nil {
		return nil, err
	}
	return nil, endStopped()
}

// StoppedStepRole is the role whose process the stop of task, a task of issue's run, stopped
// (stopTask's step_stop): the role that works the step the task stands at while it stands stopped
// (record.Store.StoppedStep of that task, read in tx on s, since a stopped task's step is no
// running step), and for task "" the step of the first stopped task while a task-stopped hold holds
// the issue, at step the role of the plan that runs it, and no role for a task that is not
// stopped, for a stop at no act, and for a stop at accepting, whose architect is the owner itself
// and runs no process of Legion's for the step. That role starts again only when its task does: a
// later version of the plan that starts the task again, or a person's todo on a stopped root,
// clears the hold in the same write that queues the role's start (startAtFirstStep), and every
// other start of that role while the hold stands finishes without acting where every start of a
// role is run (the daemon outbox's start, which asks it for task "").
func StoppedStepRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue, task string) (claim.Role, error) {
	stopped, ok, err := s.StoppedStep(ctx, tx, issue, task)
	if err != nil || !ok || stopped.Role == claim.RoleArchitect {
		return "", err
	}
	return stopped.Role, nil
}

func heldStepRole(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope) (claim.Role, error) {
	at := s.standsAt()
	for _, step := range s.issue.RunningAt(at) {
		if step.Task == s.walk.Task {
			return step.Role, nil
		}
	}
	roles, err := workingRoles(ctx, store, tx, s, at)
	if err != nil || len(roles) == 0 {
		return s.walk.endingRole(at), err
	}
	return roles[0], nil
}

func stopRefusal(s TaskScope) *intake.Refusal {
	at, issue, task := s.standsAt(), s.issue, s.walk.Task
	if at == phase.AwaitingPerson {
		return intake.TaskAwaitsPerson(issue.Key, task)
	}
	if at == phase.AwaitingChildren {
		return refused(waitingOnChildren, fmt.Sprintf("%s waits in awaiting_children, which no hold is from, so Legion cannot stop task %s there. This stop changed nothing.",
			issue.Key, task)).Refusal
	}
	return nil
}

func (e *Engine) stopUnreturned(ctx context.Context, tx pgx.Tx, s TaskScope, end StepEnd) error {
	issue, w, at := s.issue, s.walk, s.at()
	place, _ := w.placeIn(at)
	why := fmt.Sprintf("step %d (%s) failed and no earlier step of the type implementation can take the work", place.Position, w.Steps[place.Position-1].Role)
	said := fmt.Sprintf("task %s of %s was stopped: %s", w.Task, issue.Key, why)
	refusal, err := e.stopTask(ctx, tx, s, why, said, end, false)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s after its failed step: %s", w.Task, issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "task-stopped", Role: claim.Role(w.Steps[place.Position-1].Role), Phase: at, Reason: said})
}

func (e *Engine) taskStopped(ctx context.Context, tx pgx.Tx, fact intake.TaskStopped) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		return intake.Result{Refusal: intake.TaskNotFound(fact.Issue, fact.Task, nil)}, nil
	}
	group, err := e.groupOf(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if takesNoPlan(group) {
		return intake.Result{Refusal: intake.TaskNotStopped(issue.Key, group)}, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	target, onPlan := scopeOrNoPlan(*issue, stored, fact.Task)
	if !onPlan {
		var tasks []string
		for _, task := range stored.Tasks {
			tasks = append(tasks, task.Task)
		}
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, tasks)}, nil
	}
	var first *firstPlanChoice
	switch {
	case !target.walk.Stored && beforeItsWork(*issue):
		var work issueWork
		choice, err := e.selectFirstPlan(ctx, tx, issue, false, &work)
		if err != nil {
			return intake.Result{}, err
		}
		waiting := choice.plan
		tasks := []string{defaultTask}
		if waiting != nil {
			tasks = tasks[:0]
			for _, task := range waiting.Tasks {
				tasks = append(tasks, task.Task)
			}
		}
		if !slices.Contains(tasks, fact.Task) {
			return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, tasks)}, nil
		}
		first = &choice
		target.walk.Task = fact.Task
	case !target.walk.Stored:
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, nil)}, nil
	case target.walk.State == record.TaskStopped:
		return intake.Result{}, nil
	}
	w := target.walk
	disposes := target.at() == phase.AwaitingChildren
	if disposes && !othersRun(issue.Key, stored, w.Task) {
		return e.waitingRefusal(ctx, tx, *issue, w, actStopTask, claim.RoleArchitect)
	}
	if refusal := intake.FinishedTask(issue.Key, w.Task, w.State, intake.StopOfTask); refusal != nil {
		return intake.Result{Refusal: refusal}, nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(*issue, fmt.Sprintf("the owner's stop of task %s", w.Task)), nil
	}
	if disposes {
		target.issue.SetChildrenWait(nil)
	}
	from := target.standsAt()
	why := fmt.Sprintf("task %s of %s was stopped by its owner", w.Task, issue.Key)
	if disposes {
		why += fmt.Sprintf(", which ends the wait of its start of %s on the open Dispatch children of %s and starts no other task in its place", from, issue.Key)
	}
	if first != nil {
		if refusal := stopRefusal(target); refusal != nil {
			return intake.Result{Refusal: refusal}, nil
		}
		if err := e.applyFirstPlan(ctx, tx, target.issue, *first); err != nil {
			return intake.Result{}, err
		}
		if target, err = e.scopeOf(ctx, tx, target.issue, w.Task); err != nil {
			return intake.Result{}, err
		}
	}
	refusal, err := e.stopTask(ctx, tx, target, why, why, stepStopped, disposes)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	notice := record.Notice{Kind: "task-stopped", Role: target.walk.endingRole(from), Phase: from, StoppedBy: fact.By,
		Reason: why + ", the architect " + string(fact.By)}
	switch waiting := tasksWaitingOn(stored, w.Task); len(waiting) {
	case 0:
	case 1:
		notice.Reason += fmt.Sprintf(". Task %s needs it and waits; each other task goes on.", waiting[0])
	default:
		notice.Reason += fmt.Sprintf(". Tasks %s need it and wait; each other task goes on.", strings.Join(waiting, ", "))
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, notice)
}

func othersRun(key string, stored *record.StoredPlan, task string) bool {
	if stored == nil {
		return false
	}
	at := slices.IndexFunc(stored.Tasks, func(row record.PlanTask) bool { return row.Task == task })
	_, _, runs := tasksPhaseBesides(walksOf(key, stored), at)
	return runs
}

func (e *Engine) startAtFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) error {
	steps := s.walk.steps()
	if !s.walk.Stored || len(steps) == 0 {
		return fmt.Errorf("restart task %s of %s: its line %v holds no first step", s.walk.Task, s.issue.Key, s.walk.Line)
	}
	row, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return fmt.Errorf("restart task %s of %s: its plan holds no such task", s.walk.Task, s.issue.Key)
	}
	if s.issue.SlotBinding != nil && s.issue.SlotBinding.Task == s.walk.Task {
		if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
			return err
		}
	}
	issue := s.issue
	carried, err := e.carryReturn(ctx, tx, issue, s.walk.Task)
	if err != nil {
		return err
	}
	if s.walk.Place.Started() {
		counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, s.walk.Task)
		if err != nil {
			return err
		}
		counts.Pass++
		if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, s.walk.Task, counts); err != nil {
			return err
		}
	}
	from := s.standsAt()
	if from == phase.Merging {
		if err := e.endRetroBesideMerge(ctx, tx, issue, record.RetroEndRestart); err != nil {
			return err
		}
	}
	if !needsDone(s.plan, row) {
		if _, err := e.waitAtNoAct(ctx, tx, &s, reason); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task waits for the tasks it needs", "issue", issue.Key, "tree", issue.Tree, "task", s.walk.Task,
			"act", "task_released", "needs", s.walk.Needs, "reason", reason)
		return nil
	}
	if err := e.startTaskCopy(ctx, tx, &s); err != nil {
		return err
	}
	first := steps[0]
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	open, err := e.childrenHoldingStart(ctx, tx, s.issue, s.plan, first, pull.row)
	if err != nil {
		return err
	}
	to := first
	if len(open) > 0 {
		to = phase.AwaitingChildren
	}
	status := PhaseStatus(to)
	if status != issue.DispatchStatus {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(status, issue.DispatchStatus, "")); err != nil {
			return err
		}
	}
	if err := e.moveTask(ctx, tx, &s, first, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
	}
	s.issue.Status = status
	moved := s.issue
	begun := record.WaitedStart{StartReason: withCarried(reason, carried), StartPull: pull.snapshot(), StepWaitFrom: phase.Held, StartMovedBack: true,
		Readmission: readmissionIn(ctx, issue.Key)}
	if len(open) > 0 {
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task's restart at its first step waits on the issue's open Dispatch children", "issue", issue.Key,
			"tree", issue.Tree, "task", s.walk.Task, "act", "task_restarted", "from", from, "holds", first, "reason", reason)
		return e.awaitChildren(ctx, tx, s, from, childrenHold{Start: first, Task: startTaskOf(begun, moved, at), TaskPull: begun.StartPull,
			Cause: reason, Open: open, Readmission: begun.Readmission})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stopped task starts again at its first step", "issue", issue.Key, "tree", issue.Tree, "task", s.walk.Task,
		"act", "task_restarted", "from", from, "to", first, "reason", reason)
	role := s.walk.endingRole(first)
	if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, s, role, begun, pull); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
		return err
	}
	return e.mergeForwardOnEntry(ctx, tx, s)
}

func (e *Engine) waitForFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) error {
	written, err := e.waitAtNoAct(ctx, tx, &s, "")
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task stopped before its first step waits for that step again", "issue", written.Key, "tree", written.Tree,
		"task", s.walk.Task, "act", "task_released", "to", s.at(), "reason", reason)
	return nil
}

func (e *Engine) waitAtNoAct(ctx context.Context, tx pgx.Tx, s *TaskScope, reason string) (record.Issue, error) {
	if err := e.moveTask(ctx, tx, s, phase.Admitted, record.TaskPlace{}, record.TaskWaiting); err != nil {
		return record.Issue{}, err
	}
	readmission := readmissionIn(ctx, s.issue.Key)
	if reason != "" || readmission != nil {
		if err := e.store.KeepStartAtNoAct(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, reason, readmission); err != nil {
			return record.Issue{}, err
		}
	}
	written, err := e.putScope(ctx, tx, s)
	if err != nil {
		return record.Issue{}, err
	}
	return written, e.store.MarkIssueMoved(ctx, tx, written.Key, e.now())
}
