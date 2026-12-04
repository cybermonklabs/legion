package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// stopTask stops w's task of issue where it stands, in the caller's transaction, or answers why
// the task cannot stop there (stopRefusal) and writes nothing. Every stop of a task comes here, the
// owner's (taskStopped) and a failed step's with no step to take its work back (stopUnreturned), so
// no stop writes a hold the record cannot hold. A run with no plan rows stands before its first step,
// the one place taskStopped stops such a run: once the stop is judged, the plan that step would walk
// is settled (planFirstStep), the newest plan its owner gave or the project's default steps, and the
// task stops there, standing stopped before its first step (waitForFirstStep brings it back).
//
// The stop itself: the end of the step the issue stands in is named as end says (nameEnd), which
// the fact's settle writes, since the stopped task stands in no step (standingStep reads its plan's
// hold), the task keeps its place and becomes stopped with why (record.Store.StopTask), and the
// issue is held from the phase that place derives for the stopped task (record.HoldTaskStopped), as
// a failed claim's hold is written (claimFailed), with the moment its hold began where the issue
// was not held already (holdBegan). The hold keeps the task's place (moveTask) and the
// slot of the phase it is from (record.KeepsSlot reads record.StandsAt), and it writes no Dispatch
// status, since held has none (PhaseStatus). The process of the step's role is stopped with its
// session kept (the op step_stop, whose source is the daemon's, said as its reason), except for
// accepting, whose architect is the owner itself and runs no process of Legion's for the step, and a
// phase no role works. The task's state is the caller's to have read: a task done or left is no task
// to stop (StopTask refuses it).
func (e *Engine) stopTask(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, why, said string, end StepEnd) (*intake.Refusal, error) {
	if refusal := stopRefusal(issue, w.Task); refusal != nil {
		return refusal, nil
	}
	if !w.Stored {
		if err := e.planFirstStep(ctx, tx, issue); err != nil {
			return nil, err
		}
		var err error
		if w, err = e.walk(ctx, tx, issue); err != nil {
			return nil, err
		}
	}
	from := record.StandsAt(issue)
	if step, ok := standingStep(w, issue); ok {
		if err := e.nameEnd(ctx, issue, step, end); err != nil {
			return nil, err
		}
	}
	if err := e.store.StopTask(ctx, tx, issue.Key, issue.Generation, w.Task, why); err != nil {
		return nil, err
	}
	left := issue.Phase
	issue.Phase, issue.Hold = phase.Held, &record.Hold{From: from, Reason: record.HoldTaskStopped}
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return nil, err
	}
	// The stop takes the issue into held, which is a phase change and so a movement (the rule in
	// dispatchIssue), as a failed claim's hold is.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return nil, err
	}
	// The stop is one of the three moves into held, so its hold begins now (holdBegan), unless the
	// issue stood held already, as one a failed claim holds does: its hold keeps the moment it
	// began.
	if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: a task is stopped", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "reason", why)
	role, err := StoppedStepRole(ctx, e.store, tx, issue)
	if err != nil || role == "" {
		return nil, err
	}
	return nil, e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: role, Generation: issue.Generation, Reason: said})
}

// StoppedStepRole is the role whose process the stop of issue's task stopped (stopTask's
// step_stop): the role that works the step the task stands at while a task-stopped hold holds the
// issue (record.Store.StoppedStep, read in tx on s, since a stopped task's step is no running
// step), at step the role of the deployment that runs it, and no role for an issue held for any
// other reason or not held, for a stop at no act, and for a stop at accepting, whose architect is
// the owner itself and runs no process of Legion's for the step. That role starts again only when
// its task does: a later version of the plan that starts the task again, or a person's todo on a
// stopped root, clears the hold in the same write that queues the role's start (restartTask), and
// every other start of that role while the hold stands finishes without acting where every start
// of a role is run (the daemon outbox's start).
func StoppedStepRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, error) {
	stopped, ok, err := s.StoppedStep(ctx, tx, issue)
	if err != nil || !ok || stopped.Role == claim.RoleArchitect {
		return "", err
	}
	return stopped.Role, nil
}

// heldStepRole is the role of the step that works issue at the phase it works
// (record.Issue.WorkingPhase: the phase its hold is from while it is held): the first of the roles
// that work issue there (record.WorkingRoles: its running step there, or the step its stopped
// task's stop ended), and where no step stands there, the role of that phase (RoleFor). It is the
// role a held issue's notice names (HeldNotice) and a retry starts again (retryPhase).
func heldStepRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, error) {
	at := issue.WorkingPhase()
	roles, err := record.WorkingRoles(ctx, s, tx, issue, at)
	if err != nil || len(roles) == 0 {
		return RoleFor(at), err
	}
	return roles[0], nil
}

// stopRefusal is the refusal of a stop of task of issue where issue stands, and nil where the
// stop's hold can stand there. A root that waits on a person before its first step stands in
// awaiting_person, which no hold is from: the issues table refuses such a hold
// (issues_held_from_check), and a wait's columns outside awaiting_person (issues_awaiting_shape).
// So its task cannot stop there, and the owner changes it with a later version of its plan, or
// stops it once the person has answered (TaskAwaitsPerson). Every other place an issue of the
// workflow stands is one a hold is from, held itself among them, since a held issue's place is
// the phase its hold is from (record.StandsAt), except awaiting_children: no hold is from it
// either (issues_held_from_check), and taskStopped refuses a stop there first, before it calls
// stopTask (waitingRefusal).
func stopRefusal(issue record.Issue, task string) *intake.Refusal {
	if record.StandsAt(issue) == phase.AwaitingPerson {
		return intake.TaskAwaitsPerson(issue.Key, task)
	}
	return nil
}

// stopUnreturned stops w's task of issue, whose step standing in issue.Phase failed with no step
// before it of the type implementation to take its work back (returnTarget), as stop_task
// stops it (stopTask), its step ending as end says; and tells the task's owner once, in a notice
// of kind task-stopped that names the task and the failed step (StopUnreturnedNotice). No return
// happened, so no pass, pair, round or hook is counted. A failed step stands in the phase of its
// role, where a hold always stands, so the stop's refusal is an error.
func (e *Engine) stopUnreturned(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, end StepEnd) error {
	place, _ := w.PlaceOf(issue.Phase)
	why := fmt.Sprintf("step %d (%s) failed and no earlier step of the type implementation can take the work", place.Position, w.Steps[place.Position-1].Role)
	said := fmt.Sprintf("task %s of %s was stopped: %s", w.Task, issue.Key, why)
	refusal, err := e.stopTask(ctx, tx, issue, w, why, said, end)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s after its failed step: %s", w.Task, issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, issue.Key, StopUnreturnedNotice(issue.Key, w.Task, place.Position, claim.Role(w.Steps[place.Position-1].Role), issue.Phase))
}

// StopUnreturnedNotice is the task-stopped notice of task of issue, which a failed step stopped:
// the step at place, whose role is role, standing in phase, failed, and no step before it of the
// type implementation can take the work back (texts.TaskStoppedNoReturn), as an earlier release's reason said
// ("step %d (%s) failed and no earlier step of the type implementation can take the work").
func StopUnreturnedNotice(issue, task string, place int, role claim.Role, at phase.Phase) texts.TaskStoppedRecord {
	return texts.TaskStoppedRecord{NoticeHead: texts.NoticeHead{Kind: texts.TaskStopped, Issue: issue}, Role: role, Phase: at, Task: task,
		Cause: texts.TaskStoppedNoReturn, Step: place}
}

// OwnerStoppedNotice is the task-stopped notice of task of issue, which its owner's stop_task
// stopped where the issue stood, in phase at, naming role, the role of the step the stop ended
// (Role): it names the architect claim that made the call (StoppedBy), which the daemon's notice
// executor reads to publish the notice only where the architect the issue's notices reach is
// another claim (texts.TaskStoppedByOwner).
func OwnerStoppedNotice(issue, task string, at phase.Phase, role claim.Role, by claim.Token) texts.TaskStoppedRecord {
	return texts.TaskStoppedRecord{NoticeHead: texts.NoticeHead{Kind: texts.TaskStopped, Issue: issue}, Role: role, Phase: at, Task: task,
		Cause: texts.TaskStoppedByOwner, StoppedBy: by}
}

// taskStopped is the owner's stop_task of one task of a recorded issue: the task
// stops where it stands, in the fact's own transaction, as stopTask stops it, its running step
// ending stopped, with the reason that its owner stopped it. The architect the issue's notices
// reach is told in a task-stopped notice that names the architect that made the call
// (Notice.StoppedBy): the daemon's notice executor publishes it only where that is another
// claim, since the caller is answered by its own call.
//
// Apply judged the stop already on the record as the fact reads it (requestRefusal): an
// architect that owns the issue no longer, or a stop of a run the issue has left since its route
// read it (TaskStaleGeneration), is refused there, unspent, before this reads anything.
//
// An issue the record does not hold, or one with no plan rows whose work started before Legion
// took plans, has no task to stop, and a task the plan does not hold is none either (TaskNotFound,
// which lists the plan's tasks only where it has some): an issue with no plan rows changes
// nothing. An issue that stands before its first step has no plan rows yet, and its task is one
// that is not done: its task is one of the plan that step would walk, the newest plan its owner
// gave or the project's default steps, and stopTask settles that plan as it stops the task. A task
// that plan does not hold is refused first, naming the plan's tasks, and nothing is written. A
// stop of a task already stopped changes nothing and is no refusal, so a retry of a stop already
// applied finds it stopped. A task that is done, or left the workflow with its issue before it was
// done, has nothing left to stop (FinishedTask): each is refused here, before the store's
// stop, which refuses both states itself and would fail the whole fact, and before the linger a
// root's leave begins, since the task's own state is the truer answer. A stop in a lingering tree
// changes nothing and says so, and so does a stop where its hold cannot stand: a root that waits on
// a person before its first step (stopRefusal), and a parent waiting in awaiting_children, which no
// hold is from either (issues_held_from_check): its stop is refused WAITING_ON_CHILDREN, naming
// its open children and the architect's levers over them, as its sign-off and its move back are
// (waitingRefusal, dispatch://INFRA-3320 R11).
//
// An issue whose group runs the project's default steps (groupOf, takesNoPlan) takes no stop of
// its tasks from its owner: the experiment decides how the issue is done. The stop is
// answered PLAN_NOT_TAKEN before anything else is read, and the task goes on as it stood, so a
// parent of such a group in awaiting_children is answered PLAN_NOT_TAKEN, not WAITING_ON_CHILDREN.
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
	w, err := e.walk(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	switch {
	case !w.Stored && beforeItsWork(*issue):
		// The stop's task is one of the plan the issue's first step would walk: the newest its
		// owner gave, or the task default of the project's default steps.
		waiting, err := record.OwnersNewestPlan(ctx, e.store, tx, *issue)
		if err != nil {
			return intake.Result{}, err
		}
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
		w.Task = fact.Task
	case !w.Stored:
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, nil)}, nil
	case fact.Task != w.Task:
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, []string{w.Task})}, nil
	case w.State == record.TaskStopped:
		return intake.Result{}, nil
	}
	if issue.Phase == phase.AwaitingChildren {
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
	from := record.StandsAt(*issue)
	why := fmt.Sprintf("task %s of %s was stopped by its owner", w.Task, issue.Key)
	refusal, err := e.stopTask(ctx, tx, *issue, w, why, why, stepStopped)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	// The role of the step the stop ended, read on the issue as it stood before the stop: its running
	// step where the issue stood, and where no step of it runs there, the role of that phase
	// (record.Issue.WorkerAt): the architect at admitted, before the task's first step.
	return intake.Result{}, e.notice(ctx, tx, issue.Key, OwnerStoppedNotice(issue.Key, w.Task, from, issue.WorkerAt(from), fact.By))
}

// restartTask starts w's task of issue again at its first step, in the caller's transaction, for
// reason, which its log line names, and move, which that step's worker is told (PhaseMove's
// Restarted, with the plan's version and the stopped tasks for a later version). It runs on a
// person's todo
// on a root held for the stopped task (releaseHeldRoot), and for a later version of the plan that
// changes the stopped task or replaces it with a task of another id, where the work of the stopped
// task ran: it stood at an act of its line (record.TaskPlace.Started). A task stopped before its
// first step went out takes the way into that step instead (waitForFirstStep). issue is the record
// the caller writes, with any observation it keeps, and w is the walk of the task to start, which
// the caller read: the stopped task, or the new task of a later version, waiting at no act.
//
// The hold is cleared, the task runs at step 1 with its stop's reason gone (moveTask), and the
// issue stands in the phase of step 1. The Dispatch status of that phase is queued over the
// status Dispatch shows, not through Engine.status: a hold changes no status, so the record still
// reads the status of the phase the hold is from (releaseHeldRoot says the same of a release).
// Step 1's role is started at a raised entry (start), which writes the start of its step, and its
// entry counts as a move back, since it asks for the work again from the first step. The step the
// issue stood in ended when the task stopped (stopTask), so none is ended here. A task that ran
// raises its pass, so that a completion of this run takes a key of its own (the completion key
// names the task and its pass), and no pair, round or hook is counted, since no step failed; a
// new task keeps its counts of zero. After the start, the restart does what a move does after its
// start: it queues the reconcile of the tree's news (queueMovedNews), and it acts on the pull
// request's merge forward as a move from the phase the hold is from into step 1's phase does
// (mergeForwardOnEntry), so a restart into implementing drops an ask made before the hold, which
// would otherwise hold back every later ask of its head (mergeForward asks once for each head).
// The act is task_restarted, which the log line names: no row of the table moves a held issue.
//
// The start of step 1 is a phase start like any other (dispatch://INFRA-3320 R9): where a Dispatch
// child of the issue is open and its pull request has not merged, the task moves to step 1 all the
// same, and the issue waits in awaiting_children holding that start, with the task step 1's worker
// would have been given and the restart's reason as its cause (awaitChildren), in place of the
// start, so no role is started and Dispatch is written the status of awaiting_children over the
// one it shows. The guard reads the start alone (childrenHoldingStart), since the restart raises
// it from held whatever place the stop stood at, the retro or the merge among them. The return
// starts step 1 once no child is open (ReturnFromChildren).
//
// Its callers hand it a stopped task, or the new task of a later version, waiting: a task held
// for its stop is never done or left, since each write of done or left clears the issue's hold in
// the same write (endTaskWithLeave, and the merge of an issue that awaits it).
func (e *Engine) restartTask(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, reason string, move PhaseMove) error {
	steps := w.steps()
	if !w.Stored || len(steps) == 0 {
		return fmt.Errorf("restart task %s of %s: its line %v holds no first step", w.Task, issue.Key, w.Line)
	}
	if w.State != record.TaskWaiting {
		counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, w.Task)
		if err != nil {
			return err
		}
		counts.Pass++
		if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, w.Task, counts); err != nil {
			return err
		}
	}
	from, first := record.StandsAt(issue), steps[0]
	pr, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	open, err := e.childrenHoldingStart(ctx, tx, issue, first, pr)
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
	if err := e.moveTask(ctx, tx, &issue, &w, first, record.TaskRunning); err != nil {
		return err
	}
	issue.Hold, issue.Status = nil, status
	told := func(at Standing) string { return task(issue, at, record.PhaseRow{}, pr, move) }
	if len(open) > 0 {
		at, err := e.standingPart(ctx, tx, issue, w, nil)
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task's restart at its first step waits on the issue's open Dispatch children", "issue", issue.Key,
			"tree", issue.Tree, "task", w.Task, "act", "task_restarted", "from", from, "holds", first, "reason", reason)
		waiting := issue
		waiting.Phase = from
		return e.awaitChildren(ctx, tx, waiting, w, childrenHold{Start: first, Task: told(at), Cause: reason, Open: open})
	}
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	// The restart takes the issue out of held into a phase, which is a movement (the rule in
	// dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stopped task starts again at its first step", "issue", issue.Key, "tree", issue.Tree, "task", w.Task,
		"act", "task_restarted", "from", from, "to", first, "reason", reason)
	role := phase.RoleFor(first)
	if _, err := e.clearHandoff(ctx, tx, issue, w, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, issue, w, role, told, phase.Held, true); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, issue); err != nil {
		return err
	}
	return e.mergeForwardOnEntry(ctx, tx, issue, w)
}

// waitForFirstStep ends the stop of w's task of issue, a task stopped before its first step went
// out, which stands at no act (record.TaskPlace.Started), in the caller's transaction, for reason,
// which its log line names. It runs where restartTask runs for a task whose work ran. Nothing of the
// task ran, so it goes back the way a task that was never stopped goes into its first step: it waits
// at no act again with its stop's reason gone (moveTask), the hold is cleared, and the issue stands
// in admitted, where the hold is from: no stop holds a root that waits on a person (stopRefusal).
// Nothing starts here: the design gate, the waiting line and admission decide when the first step
// starts (StartFirstPhase), and no count is raised, since no run of the task ended. Admitted has no
// Dispatch status of its own (PhaseStatus), so none is written. The issue leaves held, which is a
// movement (the rule in dispatchIssue). The act is task_released, which the log line names.
func (e *Engine) waitForFirstStep(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, reason string) error {
	if err := e.moveTask(ctx, tx, &issue, &w, phase.Admitted, record.TaskWaiting); err != nil {
		return err
	}
	issue.Hold = nil
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task stopped before its first step waits for that step again", "issue", issue.Key, "tree", issue.Tree,
		"task", w.Task, "act", "task_released", "to", issue.Phase, "reason", reason)
	return nil
}
