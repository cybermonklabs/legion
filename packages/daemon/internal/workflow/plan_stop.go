package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stopTask stops s's task where it stands, in the caller's transaction, or answers why the task
// cannot stop there (stopRefusal) and writes nothing. Every stop of a task comes here, so
// no stop writes a hold the record cannot hold. A run with no plan rows stands before its first step,
// the one place taskStopped stops such a run: once the stop is judged, the plan that step would walk
// is settled (planFirstStep): its current-generation plan, or, without one, the project's default
// steps for a next change and the newest plan its owner gave or the default steps for other runs.
// The task stops there, standing stopped before its first step (waitForFirstStep brings it back).
//
// The stop itself: the end of the step the task stands in is named as end says (nameEnd), which
// the fact's settle writes, since the stopped task stands in no step (standingStep reads its plan's
// hold), and the task becomes stopped with why (record.Store.StopTask), which holds it for its stop
// (record.HoldTaskStopped) from the phase it stands at (TaskScope.standsAt), as a failed claim's
// hold is written (claimFailed); the issue is written where its tasks then put it (putScope): held
// for the stop only while no other task runs, so the stop of one task of several holds the tasks
// that need it, which wait for it (the core's NeedsDone), and each other task goes on. A stop that
// puts the issue in held records the moment its hold began where the issue was not held already
// (holdBegan). The task keeps its place where that phase is its place's (TaskScope.placedAt). Where
// it is not, as for a parent held from merging for its children, the task moves first to the place
// of that phase (moveTask), its retro's, where a parent so held stands on a run whose run_retros
// row holds retro_beside_merge false, so the hold and the place agree (putScope derives the hold
// from the place). A task held at no act whose hold's origin is unknown (Walk.HoldOriginUnknown)
// stands at held, its placedAt, so it stops where it stands, keeping that unknown origin
// (record.Store.StopTask): the issue stays held from no phase, now for the stop, and no phase is
// read into it. The hold keeps the slot of the phase it is from (record.KeepsSlot reads
// record.StandsAt), and it writes no Dispatch status, since held has none (PhaseStatus). The
// process of the step's role is stopped with its session kept (the op step_stop, whose source is
// the daemon's, said as its reason), except for accepting, whose architect is the owner itself and
// runs no process of Legion's for the step, a phase no role works, and a task whose start its
// issue's wait on its open children held (held): no worker of its step runs, and its role's claim
// may work another task's step. The task's state is the caller's to have read: a task done or left
// is no task to stop (StopTask refuses it).
func (e *Engine) stopTask(ctx context.Context, tx pgx.Tx, s TaskScope, why, said string, end StepEnd, held bool) (*intake.Refusal, error) {
	if refusal := stopRefusal(s); refusal != nil {
		return refusal, nil
	}
	if !s.walk.Stored {
		if err := e.planFirstStep(ctx, tx, s.issue); err != nil {
			return nil, err
		}
		// The scope of the stopped task of the plan the first step settled.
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
	// The run of the step the stop ends, ended once the stop has read its worker from it
	// (taskWorkerNamed), which an ended run no longer names.
	endStopped := func() error {
		if !inStep || passed {
			return nil
		}
		return e.endStoppedRun(ctx, tx, s, step)
	}
	// The task held for its children moves running to that phase's place, its retro's (Walk.PlaceOf,
	// which reads the retro's place on the line of the retro beside the merge too), since a move of
	// a held task ends its hold (record.Store.MoveTask, which writes no hold: holdTask does), and the
	// stop below stops it there.
	if s.placedAt() != from {
		place, ok := s.walk.PlaceOf(from)
		if !ok {
			return nil, fmt.Errorf("stop task %s of %s: its line %v holds no place of %s", s.walk.Task, s.issue.Key, s.walk.Line, from)
		}
		if err := e.moveTask(ctx, tx, &s, from, place, record.TaskRunning); err != nil {
			return nil, err
		}
	}
	if err := e.store.StopTask(ctx, tx, s.taskID, why); err != nil {
		return nil, err
	}
	// Where the issue stood before the stop, which holdBegan reads: the copy the one writer last
	// wrote (putStanding), read again, since a write of this fact can have moved it.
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
	// The stop takes the issue into held, which is a phase change and so a movement (the rule in
	// dispatchIssue), as a failed claim's hold is; the stop of one task of several, while another
	// runs, is a movement of the same kind: that task stopped where it stood.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return nil, err
	}
	// A stop that puts the issue in held is one of the four moves into held, so its hold begins
	// now (holdBegan), unless the issue stood held already, as one a failed claim holds does: its
	// hold keeps the moment it began. The stop of one task while another runs holds no issue and
	// dates none.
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

// heldStepRole is the role of the step that works s's task at the phase it stands at
// (TaskScope.standsAt: the phase its hold is from while it is held, and its retro for a parent
// held for its children): that task's running step there, held or not, else the first of the
// roles that work s's issue there (workingRoles, read in tx on store: a running step there, or the
// step s's stopped task's stop ended), and where no step stands there, the role that works that
// phase on s's walk (Walk.endingRole, the plan's steps). It is the role a held task's notice names
// (heldNoticeOf) and a retry starts again (retryPhase), which of a plan of several tasks is the
// role of the held task's own step, whatever other task works a step of the same phase.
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

// A stop cannot write a hold from awaiting_person or awaiting_children: issues_held_from_check
// refuses either phase. Discarding a saved child start clears the wait before reaching here.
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

// stopUnreturned stops s's task, whose step standing in the phase s's task stands at failed with
// no step before it of the type implementation to take its work back (returnTarget), as stop_task
// stops it (stopTask), its step ending as end says; and tells the task's owner once, in a notice
// of kind task-stopped whose reason names the task and the step. No return happened, so no pass,
// pair, round or hook is counted. A failed step stands in the phase of its role, where a hold
// always stands, so the stop's refusal is an error.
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

// taskStopped is the owner's stop_task of one task of a recorded issue: the task stops where it
// stands, in the fact's own transaction, as stopTask stops it, its running step ending stopped,
// with the reason that its owner stopped it, and each other task of its plan goes on, the tasks
// that need it waiting for it. The architect the issue's notices reach is told in a task-stopped
// notice of the phase the stop holds the issue from (stopTask) that names the architect that made
// the call (Notice.StoppedBy): the daemon's notice executor publishes it only where that is another
// claim, since the caller is answered by its own call. Where tasks of the plan need the stopped
// task and are neither done nor left (tasksWaitingOn), the notice names them and says that each
// other task goes on; a plan of one task has no such task, so its notice says nothing of them.
//
// Apply judged the stop already on the record as the fact reads it (requestRefusal): an
// architect that owns the issue no longer, or a stop of a run the issue has left since its route
// read it (TaskStaleGeneration), is refused there, unspent, before this reads anything.
//
// An issue the record does not hold, or one with no plan rows whose work started before Legion
// took plans, has no task to stop, and a task the plan does not hold is none either (TaskNotFound,
// which lists the plan's tasks only where it has some): an issue with no plan rows changes
// nothing. An issue that stands before its first step has no plan rows yet, and its task is one
// that is not done: its task is one of the plan that step would walk. A next change takes no plan
// of an earlier generation (planFirstStep), so without a plan of its own it stops only the task
// default. Other runs take the newest plan their owner gave or the project's default steps, and
// stopTask settles that plan as it stops the task. A task that plan does not hold is refused first,
// naming the plan's tasks, and nothing is written. A
// stop of a task already stopped changes nothing and is no refusal, so a retry of a stop already
// applied finds it stopped. A task that is done, or left the workflow with its issue before it was
// done, has nothing left to stop (FinishedTask): each is refused here, before the store's
// stop, which refuses both states itself and would fail the whole fact, and before the linger a
// root's leave begins, since the task's own state is the truer answer. A stop in a lingering tree
// changes nothing and says so, and so does a stop where its hold cannot stand: a root that waits on
// a person before its first step (stopRefusal), and the task whose start the issue's wait on its
// open children holds while no other task runs, so the parent waits in awaiting_children, which no
// hold is from either (issues_held_from_check): its stop is refused WAITING_ON_CHILDREN, naming
// the open children and the architect's levers over them, as the sign-off and the move back are
// (waitingRefusal). Every other task of the parent stops where it
// stands, whatever the wait: its own standing, not the parent's, says whether it can stop.
//
// The stop of the task whose start the issue's wait on its open children holds (the wait's owner,
// record.ChildrenWait.Owner), while another task of the issue runs and so the issue stands where
// that work puts it, is the architect's one disposal of that wait: the wait ends with its owner,
// in the transaction of the stop and through its one writer (record.Issue.SetChildrenWait), the
// owner stops where it stands, at the place of the start the wait held, with the hold of a stop
// from that start's phase, and nothing starts in its place: no worker of the held start runs, so
// no process is stopped (stopTask's held), and no other task takes the start. A later version of
// the plan may then remove the stopped owner, or give a task of its name again, as for any stopped
// task: no wait stands for either. A stop the request's rules refuse (requestRefusal), and a stop
// the daemon makes itself (stopRefusal), end no wait.
//
// A stop while a task of the issue verifies is refused before anything is written
// (stopWhileVerifyingRefusal): its hold would leave the issue in held with its own state
// verifying, where its close, its next change and a todo move nothing.
//
// An issue whose plan group runs the project's default steps takes no stop of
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
	if group.UsesDefaultPlan() {
		return intake.Result{Refusal: intake.TaskNotStopped(issue.Key, group)}, nil
	}
	// The stopped task is read on its own scope (scopeOrNoPlan), whatever the plan's count of tasks;
	// a run with no plan rows is its issue (noPlanScope).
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
	if refusal, err := e.stopWhileVerifyingRefusal(ctx, tx, *issue, fact.Task); err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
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
	// The owner of the issue's wait on its open children stands in that wait while another task
	// runs: its stop ends the wait, owner and all, in this transaction, and the task stops at the
	// place of the start the wait held, from that start's phase, with no worker to stop.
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
	// The role of the step the stop ended, read on the stopped task's walk as it stood before the
	// stop (Walk.endingRole): at step the role of the step at the task's place, never another task's
	// step there, and the role of the phase everywhere else: the architect at admitted, before the
	// task's first step.
	notice := record.Notice{Kind: "task-stopped", Role: target.walk.endingRole(from), Phase: from, StoppedBy: fact.By,
		Reason: why + ", the architect " + string(fact.By)}
	// The tasks that need the stopped task wait for it, and the notice names them (tasksWaitingOn).
	switch waiting := tasksWaitingOn(stored, w.Task); len(waiting) {
	case 0:
	case 1:
		notice.Reason += fmt.Sprintf(". Task %s needs it and waits; each other task goes on.", waiting[0])
	default:
		notice.Reason += fmt.Sprintf(". Tasks %s need it and wait; each other task goes on.", strings.Join(waiting, ", "))
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, notice)
}

// verifyingBlocksStop says whether a stop of a task of issue cannot stand because a task of issue
// verifies (CoreEvents.TaskVerifies: its own state is verifying, and the task its verifying stands
// over reads verifying). A stop taken then holds the issue in held with its own state verifying,
// and in that phase nothing moves it: the close's read returns at once (closeChecksRead reads the
// phase verifying), so does the judge of a next change (startChangeIfDue), and a todo releases no
// stopped task while a task verifies (releaseHeldRoot). No task of the issue runs while its merged
// work verifies; a version that adds a task opens its next change. It is the one read of that rule,
// which both stop doors take: the owner's stop (stopWhileVerifyingRefusal, through taskStopped) and
// the boot's stop of a task whose step no role may start (stopLostRoles).
func (e *Engine) verifyingBlocksStop(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	if issue.OwnState != record.IssueVerifying {
		return false, nil
	}
	return e.coreEvents.TaskVerifies(ctx, tx, issue.Key)
}

// stopWhileVerifyingRefusal is the refusal of the owner's stop of task of issue while a task of
// issue verifies (verifyingBlocksStop), and nil where none does (intake.TaskWhileWorkVerifies).
func (e *Engine) stopWhileVerifyingRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (*intake.Refusal, error) {
	blocks, err := e.verifyingBlocksStop(ctx, tx, issue)
	if err != nil || !blocks {
		return nil, err
	}
	return intake.TaskWhileWorkVerifies(issue.Key, task), nil
}

// othersRun says whether a task of stored, the plan of the issue keyed key, other than task runs
// (tasksPhaseBesides over the plan's walks with task left out), so that work, not the wait of
// task, puts the issue where it stands (derivedStanding). A run with no plan rows has no other task.
func othersRun(key string, stored *record.StoredPlan, task string) bool {
	if stored == nil {
		return false
	}
	at := slices.IndexFunc(stored.Tasks, func(row record.PlanTask) bool { return row.Task == task })
	_, _, runs := tasksPhaseBesides(walksOf(key, stored), at)
	return runs
}

// startAtFirstStep starts s's task again at its first step, in the caller's transaction, for
// reason, which that step's worker is told, whatever the plan's count of tasks: the one restart of
// a stopped task. It runs on a person's todo on a root held for the stopped task, where the work
// of that task ran: it stood at an act of its line (releaseHeldRoot, record.TaskPlace.Started); a
// task stopped there before its first step went out takes the way into that step instead
// (waitForFirstStep). It runs too for a later version of the plan that changes the stopped task or
// replaces it with a task of another id, once the run's work started: a task of the version before
// stood at an act of its line (afterVersion, writtenVersion.started), whatever the stopped task's
// own place; before the work started the task takes the way into its first step instead. s is the
// scope the caller read, its copy carrying any observation the caller keeps: the stopped task, or
// the new task of a later version, waiting at no act. It answers whether the task waits at no act
// for its needs, which the caller's ready selection then starts once they let it.
//
// The restarted work takes each eligible open report of this generation for its task
// (carryReturn), before a start is composed or held for children. The start task names every report
// the generation carries for that task (withCarried), those an earlier return of it carried among
// them, read from the record.
//
// Where its work ran (record.TaskPlace.Started) its pass is raised, so a completion of this run
// takes a key of its own (the completion key names the task and its pass), and no pair, round or
// hook is counted, since no step failed; a task stopped before its first step went out, and a new
// task, keep their counts. A task that stood at its merge leaves it whether it starts or waits, so
// the open retro beside that merge ends first, as a restart (endRetroBesideMerge). Whether it
// waits is the workflow core's rule (coreworkflow.RestartWaits), read on the needs its plan row
// names: a task that needs a task waits at no act, its stop's reason gone (moveTask), keeping its
// start's reason and the person's re-admission on its own row (waitAtNoAct); the reports it carries
// stay on their own rows. The core's ready selection starts it once its needs let it, as any
// waiting task (readyTasks), the version's own selection among them, and its start names that
// reason and those reports. Else it takes its branch (startTaskCopy: the one it was given at its
// first start, or its first), and the core decides the start on the task as it stood before the
// restart moved it (CoreEvents.ReadyFirstStart, from its stopped place, standing and count of
// passes): the start writeRestart writes.
//
// Its callers hand it a stopped task, or the new task of a later version, waiting: a task held
// for its stop is never done or left, since each write of done or left clears the issue's hold in
// the same write (endTaskWithLeave, and the merge of an issue that awaits it).
func (e *Engine) startAtFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) (bool, error) {
	steps := s.walk.steps()
	if !s.walk.Stored || len(steps) == 0 {
		return false, fmt.Errorf("restart task %s of %s: its line %v holds no first step", s.walk.Task, s.issue.Key, s.walk.Line)
	}
	row, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return false, fmt.Errorf("restart task %s of %s: its plan holds no such task", s.walk.Task, s.issue.Key)
	}
	waits := coreworkflow.RestartWaits(row.Needs)
	if s.issue.SlotBinding != nil && s.issue.SlotBinding.Task == s.walk.Task {
		if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
			return false, err
		}
	}
	issue := s.issue
	carried, err := e.carryReturn(ctx, tx, issue, s.walk.Task)
	if err != nil {
		return false, err
	}
	counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, s.walk.Task)
	if err != nil {
		return false, err
	}
	if s.walk.Place.Started() {
		counts.Pass++
		if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, s.walk.Task, counts); err != nil {
			return false, err
		}
	}
	// Before the task waits: a task that waits for a need leaves its merge too, and must not wait at
	// no act under an open run of that merge's retro.
	from := s.standsAt()
	if from == phase.Merging {
		if err := e.endRetroBesideMerge(ctx, tx, issue, retroKeyOf(s), record.RetroEndRestart); err != nil {
			return false, err
		}
	}
	if waits {
		if _, err := e.waitAtNoAct(ctx, tx, &s, reason); err != nil {
			return false, err
		}
		e.logOnCommit(ctx, "workflow: a stopped task waits for the tasks it needs", "issue", issue.Key, "tree", issue.Tree, "task", s.walk.Task,
			"act", "task_released", "needs", s.walk.Needs, "reason", reason)
		return true, nil
	}
	stopped, waiting := s.walk.Place, s.walk.State == record.TaskWaiting
	if err := e.startTaskCopy(ctx, tx, &s); err != nil {
		return false, err
	}
	ctx = context.WithValue(ctx, restartKey{}, &restarting{s: s, issue: issue, from: from, carried: carried})
	return false, e.coreEvents.ReadyFirstStart(ctx, tx, issue.Key, coreworkflow.ReadyFirstStart{Task: s.walk.Task, Origin: coreworkflow.ReadyFromRestart,
		Source: coreworkflow.ReadyRestart, Cause: reason, Waiting: waiting, Pass: int64(counts.Pass)}, stopped)
}

// restartKey is the context key of the restart startAtFirstStep has under way, which the workflow
// core's decision of its start hands back to writeRestart in the same call.
type restartKey struct{}

// restarting is a restart under way: s, the task's scope as the restart left it, with its branch and
// the observation its caller keeps; issue, the issue as the restart read it; from, where the task
// stood; and carried, the reports the restart carries for it (carryReturn).
type restarting struct {
	s       TaskScope
	issue   record.Issue
	from    phase.Phase
	carried []record.Defect
}

// writeRestart writes the start the workflow core decided for the restart of s's task (op): where s
// is the restart startAtFirstStep has under way for that task, its scope as the restart left it,
// else the task's scope on the plan the carrier read, with the reports the generation carries for
// it. The task runs at step 1 with its stop's reason gone (moveTask), waiting for the first join of
// its needs where the core named one (op.Join: a task on a branch of its own, joinFirst), and the
// issue stands where its tasks then put it (putScope): for a task alone, the phase of step 1. The
// Dispatch status of that phase is queued over the status Dispatch shows, not through
// Engine.status: a hold changes no status, so the record still reads the status of the phase the
// hold is from (releaseHeldRoot says the same of a release). Step 1's role is started at a raised
// entry (start), which writes the start of its step, and its entry counts as a move back, since it
// asks for the work again from the first step; its task, start commit and new run name the one
// pull request this start chooses on its
// task's branch (startPull). The step the task stood in ended when it stopped (stopTask), so none is
// ended here. After the start, the restart does what a move does after its start: it queues the
// reconcile of the tree's news (queueMovedNews), and it raises the entry's observation
// (raiseEntry, EntryApplied{restart_from_stop}), whose merge forward the workflow core decides as
// it does for a move from the phase the hold is from into step 1's phase, so a restart into
// implementing drops an ask made before the hold, which would otherwise hold back every later ask
// of its head (mergeForward asks once for each head). The act is task_restarted, which the log
// line names: no row of the table moves a held issue.
//
// Where the core holds the start for the issue's open children (op.Act is ReadyHold, the rule of the
// issue's boundary at step 1's phase, childwait.HoldsStart), the task moves to step 1 all the same,
// and the issue waits in awaiting_children holding that start, with the task step 1's worker would
// have been given and the restart's reason as its cause (awaitChildren), in place of the start, so
// no role is started and Dispatch is written the status of awaiting_children over the one it shows.
// The return starts step 1 once no child holds it (ReturnFromChildren).
func (e *Engine) writeRestart(ctx context.Context, tx pgx.Tx, s TaskScope, op coreworkflow.ReadyOp) error {
	issue, from := s.issue, s.standsAt()
	var carried []record.Defect
	if r, ok := ctx.Value(restartKey{}).(*restarting); ok && r.issue.Key == s.issue.Key && r.s.walk.Task == s.walk.Task {
		s, issue, from, carried = r.s, r.issue, r.from, r.carried
	} else {
		open, err := e.store.OpenDefects(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		carried = carriedForTask(open, issue, s.walk.Task)
	}
	steps := s.walk.steps()
	if len(steps) == 0 {
		return fmt.Errorf("restart task %s of %s: its line %v holds no first step", s.walk.Task, issue.Key, s.walk.Line)
	}
	first, reason, held := steps[0], op.Cause, op.Act == coreworkflow.ReadyHold
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	to := first
	if held {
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
	if op.Join {
		if err := e.joinFirst(ctx, tx, &s); err != nil {
			return err
		}
	}
	s.issue.Status = status
	moved := s.issue
	begun := record.WaitedStart{StartReason: withCarried(reason, carried), StartPull: pull.snapshot(), StepWaitFrom: phase.Held, StartMovedBack: true,
		Readmission: readmissionIn(ctx, issue.Key)}
	if held {
		at, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task's restart at its first step waits on the issue's open Dispatch children", "issue", issue.Key,
			"tree", issue.Tree, "task", s.walk.Task, "act", "task_restarted", "from", from, "holds", first, "reason", reason)
		return e.awaitChildren(ctx, tx, s, from, childrenHold{Start: first, Task: startTaskOf(begun, moved, at), TaskPull: begun.StartPull,
			Cause: reason, Open: openChildrenOf(op.Children), Readmission: begun.Readmission})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	// The restart takes the issue out of held into a phase, which is a movement (the rule in
	// dispatchIssue).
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
	return e.raiseEntry(ctx, tx, s, coreworkflow.EntryRestartFromStop)
}

// waitForFirstStep ends the stop of s's task, a task stopped before its first step went out, which
// stands at no act (record.TaskPlace.Started), in the caller's transaction, for reason, which its
// log line names. It runs where startAtFirstStep runs for a task whose work ran. Nothing of the task
// ran, so it goes back the way a task that was never stopped goes into its first step: it waits at
// no act again with its stop's reason gone (moveTask), the hold is cleared, and the issue stands
// where its tasks put it (putScope): for a task alone, admitted, where the hold is from, since no
// stop holds a root that waits on a person (stopRefusal). Nothing starts here: the design gate, the
// waiting line and admission decide when the first step starts (StartFirstPhase), and no count is
// raised, since no run of the task ended. Admitted has no Dispatch status of its own
// (PhaseStatus), so none is written. The issue leaves held, which is a movement (the rule in
// dispatchIssue). The act is task_released, which the log line names.
func (e *Engine) waitForFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) error {
	written, err := e.waitAtNoAct(ctx, tx, &s, "")
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task stopped before its first step waits for that step again", "issue", written.Key, "tree", written.Tree,
		"task", s.walk.Task, "act", "task_released", "to", s.at(), "reason", reason)
	return nil
}

// waitAtNoAct ends the stop of s's task into a wait at no act, in the caller's transaction, and
// answers the issue as written: the task waits again with its stop's reason gone (moveTask), the
// hold is cleared, the issue is written where its tasks put it (putScope), and its leaving held is
// marked as a movement (the rule in dispatchIssue). Its callers each log their own act:
// waitForFirstStep, and startAtFirstStep for a task a need of which is not done. The task's row
// keeps reason for its first start and, where a held root's release ends the stop
// (withReadmission), that person's re-admission (record.Store.KeepStartAtNoAct). Admission or a
// need's completion makes that start on a later fact (WriteReadyStart), which reads both before
// moving the task, and reads the reports a return carries for the task from their own rows
// (carriedForTask).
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
