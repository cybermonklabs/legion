package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// stopTask stops s's task where it stands, in the caller's transaction, or answers why the task
// cannot stop there (stopRefusal) and writes nothing. Every stop of a task comes here. A run with
// no plan rows stands before its first step, the one place taskStopped stops such a run: once the
// stop is judged, the plan that step would walk is settled (planFirstStep): its current-generation
// plan, or, without one, the project's default steps for a next change and the newest plan its
// owner gave or the default steps for other runs. The task stops there, standing stopped before
// its first step (waitForFirstStep brings it back).
//
// The stop itself: the end of the step the task stands in is named as end says (nameEnd), which
// the fact's settle writes, since the stopped task stands in no step, and the task becomes
// stopped with why (record.Store.StopTask) at its place. A stop is a state of the task, never a
// hold of its issue: the stopped task stands at its place's phase with no hold (record.TaskStanding)
// and holds no admission slot (record.SlotRule.KeepsSlot reads record.Issue.TasksStopped). The
// issue is written where its tasks then put it (putScope): the tasks that need the stopped task
// wait for it (startReady), and each other task goes on. Where another task stands held and none
// runs, the stop leaves the issue held for that task's hold, and that hold's beginning is recorded
// where the issue was not held already (holdBegan). The task keeps its place where the phase it
// stands at is its place's (TaskScope.placedAt). Where it is not, as for a parent held from merging
// for its children, the task moves first to the place of that phase (moveTask), its retro's. The
// stop writes no Dispatch status. The process of the step's role is stopped with its session kept
// (the op step_stop, whose source is the daemon's, said as its reason), except for accepting,
// whose architect is the owner itself and runs no process of Legion's for the step, a phase no
// role works, and a task whose start its issue's wait on its open children held (held): no worker
// of its step runs, and its role's claim may work another task's step. The task's state is the
// caller's to have read: a task done or left is no task to stop (StopTask refuses it).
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
	if step, ok := standingStep(s); ok && !passed {
		if err := e.nameEnd(ctx, s.issue, step, end); err != nil {
			return nil, err
		}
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
	// The stop of one task is a movement of its issue (the rule in dispatchIssue): that task
	// stopped where it stood.
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return nil, err
	}
	// A stop that leaves the issue held for another task's hold, where none runs, is the move of
	// a task that leaves the issue held for another task's hold, so that hold begins now
	// (holdBegan), unless the issue stood held already.
	if heldAsWritten(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return nil, err
		}
	}
	e.logOnCommit(ctx, "workflow: a task is stopped", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "reason", why,
		"wait", waited)
	if waited != record.StepWaitNone || passed || held {
		return nil, nil
	}
	role, err := StoppedTaskRole(ctx, e.store, tx, issue, w.Task)
	if err != nil || role == "" {
		return nil, err
	}
	named, err := e.taskWorkerNamed(ctx, tx, s, role)
	if err != nil {
		return nil, err
	}
	return nil, e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.Generation, Reason: said})
}

// StoppedTaskRole is the role whose process the stop of task, a task of issue's run, stopped
// (stopTask's step_stop): the role that works the act the task stands stopped at
// (record.StoredPlan.StoppedRole, read in tx on s), for task "" that of the first stopped task
// while the issue's tasks are each stopped, done or left (record.Issue.TasksStopped), and no role
// for a task that is not stopped, for a stop at no act, and for a stop at accepting, whose
// architect is the owner itself and runs no process of Legion's for the step. That role starts
// again only when its task does (restartTask): every other start of it finishes without acting
// where every start of a role is run (the daemon outbox's start).
func StoppedTaskRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue, task string) (claim.Role, error) {
	if task == "" && !issue.TasksStopped {
		return "", nil
	}
	stored, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return "", err
	}
	for _, row := range stored.Tasks {
		if task != "" && row.Task != task {
			continue
		}
		role, ok := stored.StoppedRole(row.Task)
		switch {
		case ok && role == claim.RoleArchitect:
			return "", nil
		case ok:
			return role, nil
		case task != "":
			return "", nil
		}
	}
	return "", nil
}

// heldStepRole is the role of the step that works s's task at the phase it stands at
// (TaskScope.standsAt: the phase its hold is from while it is held, and its retro for a parent
// held for its children): that task's running step there, held or not, else the first of the
// roles of the running steps of s's issue there (record.Issue.RolesAt), and where no step stands
// there, the role that works that phase on s's walk (Walk.endingRole, the plan's steps). It is the
// role a held task's notice names (heldNoticeOf) and a retry starts again (retryPhase), which of a
// plan of several tasks is the role of the held task's own step, whatever other task works a step
// of the same phase.
func heldStepRole(s TaskScope) claim.Role {
	at := s.standsAt()
	for _, step := range s.issue.RunningAt(at) {
		if step.Task == s.walk.Task {
			return step.Role
		}
	}
	if roles := s.issue.RolesAt(at); len(roles) > 0 {
		return roles[0]
	}
	return s.walk.endingRole(at)
}

// stopRefusal is the refusal of a stop of s's task where it stands (TaskScope.standsAt), and nil
// where the stop can stand there. A root that waits on a person before its first step stands in
// awaiting_person, and the table refuses a wait's columns outside it (issues_awaiting_shape), so
// its task cannot stop there, and the owner changes it with a later version of its plan, or stops
// it once the person has answered (TaskAwaitsPerson). The task of a parent that waits in
// awaiting_children cannot stop there either (WAITING_ON_CHILDREN): the task whose start the
// parent's wait holds stands there, whatever its other tasks do. The owner's stop_task of a parent
// in awaiting_children is refused before it comes this far, with the open children named
// (waitingRefusal), and its stop of the wait's owner while another task of the parent runs ends
// the wait first (taskStopped), so this refusal, which reads no children, answers a stop the
// daemon makes itself, which ends no wait: at its boot, a parent may wait there with no child of
// it open, until the next admission pass takes it back (ReturnFromChildren). Every other phase a
// task of the workflow stands at is one a stop can stand at, a held task's among them: the phase
// its hold is from, or its retro for a parent held for its children.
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
// pair, round or hook is counted. A failed step stands in the phase of its role, where a stop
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
// notice of the phase the task stood at (stopTask) that names the architect that made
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
// changes nothing and says so, and so does a stop where it cannot stand: a root that waits on a
// person before its first step (stopRefusal), and the task whose start the issue's wait on its
// open children holds while no other task runs, so the parent waits in awaiting_children: its stop
// is refused WAITING_ON_CHILDREN, naming the open children and the architect's levers over them,
// as the sign-off and the move back are (waitingRefusal, dispatch://INFRA-3320 R11). Every other
// task of the parent stops where it stands, whatever the wait: its own standing, not the parent's,
// says whether it can stop.
//
// The stop of the task whose start the issue's wait on its open children holds (the wait's owner,
// record.ChildrenWait.Owner), while another task of the issue runs and so the issue stands where
// that work puts it, is the architect's one disposal of that wait: the wait ends with its owner,
// in the transaction of the stop and through its one writer (record.Issue.SetChildrenWait), the
// owner stops where it stands, at the place of the start the wait held, and nothing starts in its
// place: no worker of the held start runs, so
// no process is stopped (stopTask's held), and no other task takes the start. A later version of
// the plan may then remove the stopped owner, or give a task of its name again, as for any stopped
// task: no wait stands for either. A stop the request's rules refuse (requestRefusal), and a stop
// the daemon makes itself (stopRefusal), end no wait.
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
	switch {
	case !target.walk.Stored && beforeItsWork(*issue):
		waiting, err := e.ownersPlanForFirstStep(ctx, tx, *issue)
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

// restartTask starts s's task again, in the caller's transaction, for reason, which the worker it
// starts is told, whatever the plan's count of tasks: the one restart of a stopped task. It runs
// for a later version of the plan that changes the stopped task or replaces it with a task of
// another id, once the run's work started: a task of the version before stood at an act of its
// line (afterVersion, writtenVersion.started), whatever the stopped task's own place; before the
// work started the task takes the way into its first step instead (waitForFirstStep). s is the
// scope the caller read after the version was written: the stopped task, or the new task of a
// later version, waiting at no act. before is the stopped task's steps before the version, which
// say where it starts again (restartPlace): at the step where it stopped, or at the earliest step
// the version added or altered before it, never at its first step only because it stopped.
//
// Where its work ran (record.TaskPlace.Started) its pass is raised, so a completion of this run
// takes a key of its own (the completion key names the task and its pass), and no pair, round or
// hook is counted, since no step failed; a new task keeps its counts. Where a task it needs is not
// done, it waits at no act, its stop's reason gone (moveTask), and starts at its first step when
// its needs are done (startReady): a version that changed what it needs changed the work of every
// step of it. Else it takes its branch (startTaskCopy: the one it was given at its first start, or
// its first), runs at its restart place with its stop's reason gone (moveTask), and the issue
// stands where its tasks then put it (putScope). The Dispatch status of the phase of that place is
// queued over the status Dispatch shows, not through Engine.status: the record still reads the
// status of the phase the task stopped at. An issue a move to backlog paused is queued no status:
// it keeps the status Dispatch shows until its pause ends (R7, R36). The role of that place
// is started at a raised entry (start), which writes the start of its step, and its entry counts as
// a move back from the phase the task stood at, since it asks for the work of that step again; its
// task, start commit and new run name the one pull request this start chooses on its task's branch.
// The step the task stood in ended when it stopped (stopTask), so none is ended here; a restart
// that moves the task back out of its merge ends the open retro beside that merge
// (endRetroAtReturn). After the start, the restart does what a move does after its start: it
// queues the reconcile of the tree's news (queueMovedNews), and it acts on the pull request's
// merge forward as a move into the phase of its place does (mergeForwardOnEntry). Then, where a
// read would decide a conflict the record holds, which no read decided while the task was
// stopped, it asks GitHub's merge state again (readConflictAgain). The act is task_restarted,
// which the log line names.
//
// The start is a phase start like any other (dispatch://INFRA-3320 R9): where a Dispatch child of
// the issue is open and its pull request has not merged, the task moves to its place all the same,
// and the issue waits in awaiting_children holding that start, with the task its worker would have
// been given and the restart's reason as its cause (awaitChildren), in place of the start, so no
// role is started, and Dispatch is written the status of awaiting_children over the one it shows,
// unless a move to backlog paused the issue.
// The wait drops the merge forward of the task's pull request (awaitChildren) in place of the
// entry rule, and no conflict read is asked, here or at the return (ReturnFromChildren), which
// starts the task once no child is open.
//
// Its callers hand it a stopped task, or the new task of a later version, waiting: a stopped task
// is never done or left.
func (e *Engine) restartTask(ctx context.Context, tx pgx.Tx, s TaskScope, before []record.PlanStep, reason string) error {
	if !s.walk.Stored || len(s.walk.Steps) == 0 {
		return fmt.Errorf("restart task %s of %s: its line %v holds no step", s.walk.Task, s.issue.Key, s.walk.Line)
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
	if !needsDone(s.plan, row) {
		if _, err := e.waitAtNoAct(ctx, tx, &s); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task waits for the tasks it needs", "issue", issue.Key, "tree", issue.Tree, "task", s.walk.Task,
			"act", "task_released", "needs", s.walk.Needs, "reason", reason)
		return nil
	}
	if err := e.startTaskCopy(ctx, tx, &s); err != nil {
		return err
	}
	from, place := s.standsAt(), restartPlace(before, s.walk.Steps, s.walk.Place)
	at := record.PhaseAt(s.walk.Line, place, record.TaskRunning)
	if !slices.Contains(s.walk.Line, at) {
		place = record.TaskPlace{Kind: record.PlaceStep, Position: len(s.walk.Steps)}
		at = record.PhaseAt(s.walk.Line, place, record.TaskRunning)
	}
	if from == phase.Merging && place.Kind != record.PlaceMerge {
		if err := e.endRetroAtReturn(ctx, tx, issue); err != nil {
			return err
		}
	}
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return err
	}
	open, err := e.childrenHoldingStart(ctx, tx, s.issue, s.plan, at, pull.row)
	if err != nil {
		return err
	}
	to := at
	if len(open) > 0 {
		to = phase.AwaitingChildren
	}
	// An issue a move to backlog paused keeps the status Dispatch shows until its pause ends, as
	// Engine.status keeps it: a plan edit alone does not change the status of backlogged work.
	status := PhaseStatus(to)
	if status != issue.DispatchStatus && issue.Backlog == nil {
		if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(status, issue.DispatchStatus, "")); err != nil {
			return err
		}
	}
	if err := e.moveTask(ctx, tx, &s, at, place, record.TaskRunning); err != nil {
		return err
	}
	s.issue.Status = status
	moved := s.issue
	begun := record.WaitedStart{StartReason: reason, StartPull: pull.snapshot(), StepWaitFrom: from, StartMovedBack: true,
		Readmission: readmissionIn(ctx, issue.Key)}
	if len(open) > 0 {
		standing, err := e.standingPart(ctx, tx, s, nil, pull)
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task's restart waits on the issue's open Dispatch children", "issue", issue.Key,
			"tree", issue.Tree, "task", s.walk.Task, "act", "task_restarted", "from", from, "holds", at, "reason", reason)
		return e.awaitChildren(ctx, tx, s, from, childrenHold{Start: at, Task: startTaskOf(begun, moved, standing), TaskPull: begun.StartPull,
			Cause: reason, Open: open, Readmission: begun.Readmission})
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, e.now()); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a stopped task starts again", "issue", issue.Key, "tree", issue.Tree, "task", s.walk.Task,
		"act", "task_restarted", "from", from, "to", at, "place", place, "reason", reason)
	role := s.walk.endingRole(at)
	if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, s, role, begun, pull); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
		return err
	}
	if err := e.mergeForwardOnEntry(ctx, tx, s); err != nil {
		return err
	}
	return e.readConflictAgain(ctx, tx, s)
}

// readConflictAgain asks GitHub's merge state of s's pull request again, once the transaction
// commits, where a read would decide a conflict confirmed at its head that the record holds: no
// read decided it while the task was stopped (mergeability), and the entry rule asks only in
// merging or for an ask already open (mergeForwardOnEntry), so the read decides it where the task
// starts again, as a confirming read decides it for a running task. A first conflict read not yet
// confirmed is left to the ConflictConfirm row's own read, which runs whatever the task's state
// (record.ConflictConfirm, the daemon's conflictConfirm). The task runs by now, so the standing readDecidesConflict reads is the
// restart's place, and its reviewer row is the one the restart left: none at a review, which the
// restart clears (clearHandoff).
func (e *Engine) readConflictAgain(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	if e.cfg.ReadMergeState == nil {
		return nil
	}
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || !classify.ConflictRound(*pr) || !readDecidesConflict(s, nil, *pr) {
		return err
	}
	read := keyOf(*pr)
	store.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
	return nil
}

// restartPlace is where a stopped task that stood at stopped, whose steps were before and are
// after once a later version changed it, starts again (restartTask). Steps are matched by what
// they are, their role, agent key and type, on a longest common run of the two lists
// (keptSteps), so a step the version only moved up or down keeps its work. The place is the
// earliest step of after that the version added or altered (one with no match) before the
// stopped step, else the stopped step at its position in after; where the version removed the
// stopped step, the next step that stays, and where it removed every step from there on, the
// task's last step. A task stopped at its retro or its merge stands past every step: it starts at
// the earliest step the version added or altered, else where it stopped. A task that stood at no
// act, as a new task of a later version does, starts at its first step.
func restartPlace(before, after []record.PlanStep, stopped record.TaskPlace) record.TaskPlace {
	if !stopped.Started() {
		return record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	}
	at := len(before)
	if stopped.Kind == record.PlaceStep {
		at = stopped.Position - 1
	}
	for j, kept := range keptSteps(before, after) {
		if kept < 0 || kept >= at {
			return record.TaskPlace{Kind: record.PlaceStep, Position: j + 1}
		}
	}
	if stopped.Kind == record.PlaceStep {
		return record.TaskPlace{Kind: record.PlaceStep, Position: len(after)}
	}
	return stopped
}

// keptSteps is, for each step of after, the index in before of the step it keeps on a longest
// common run of the two lists by role, agent key and type, or -1 for a step the version added or
// altered.
func keptSteps(before, after []record.PlanStep) []int {
	same := func(i, j int) bool {
		return before[i].Role == after[j].Role && before[i].AgentKey == after[j].AgentKey && before[i].Type == after[j].Type
	}
	n, m := len(before), len(after)
	run := make([][]int, n+1)
	for i := range run {
		run[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if same(i, j) {
				run[i][j] = run[i+1][j+1] + 1
			} else {
				run[i][j] = max(run[i+1][j], run[i][j+1])
			}
		}
	}
	kept := make([]int, m)
	for j := range kept {
		kept[j] = -1
	}
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case same(i, j) && run[i][j] == run[i+1][j+1]+1:
			kept[j] = i
			i, j = i+1, j+1
		case run[i+1][j] >= run[i][j+1]:
			i++
		default:
			j++
		}
	}
	return kept
}

// waitForFirstStep ends the stop of s's task, a task stopped before its first step went out, which
// stands at no act (record.TaskPlace.Started), in the caller's transaction, for reason, which its
// log line names. It runs where restartTask runs for a task whose work ran. Nothing of the task
// ran, so it goes back the way a task that was never stopped goes into its first step: it waits at
// no act again with its stop's reason gone (moveTask), and the issue stands where its tasks put it
// (putScope): for a task alone, admitted. Nothing starts here: the design gate, the waiting line
// and admission decide when the first step starts (StartFirstPhase), and no count is raised, since
// no run of the task ended. Admitted has no Dispatch status of its own (PhaseStatus), so none is
// written. The act is task_released, which the log line names.
func (e *Engine) waitForFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) error {
	written, err := e.waitAtNoAct(ctx, tx, &s)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task stopped before its first step waits for that step again", "issue", written.Key, "tree", written.Tree,
		"task", s.walk.Task, "act", "task_released", "to", s.at(), "reason", reason)
	return nil
}

// waitAtNoAct ends the stop or the hold of s's task into a wait at no act, in the caller's
// transaction, and answers the issue as written: the task waits again with its stop's reason gone
// (moveTask), the issue is written where its tasks put it (putScope), and the move is marked as a
// movement (the rule in dispatchIssue). Its callers each log their own act: waitForFirstStep,
// restartTask for a task a need of which is not done, and a held task's release at no act
// (retryPhaseAs). Where a held root's release ends the hold (withReadmission), the task's row keeps
// that person's re-admission for the start of its first step (record.Store.SetStartReadmission),
// which admission or the completion of a need makes on a later fact (startReady), so that start
// names it.
func (e *Engine) waitAtNoAct(ctx context.Context, tx pgx.Tx, s *TaskScope) (record.Issue, error) {
	if err := e.moveTask(ctx, tx, s, phase.Admitted, record.TaskPlace{}, record.TaskWaiting); err != nil {
		return record.Issue{}, err
	}
	if readmission := readmissionIn(ctx, s.issue.Key); readmission != nil {
		if err := e.store.SetStartReadmission(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, readmission); err != nil {
			return record.Issue{}, err
		}
	}
	written, err := e.putScope(ctx, tx, s)
	if err != nil {
		return record.Issue{}, err
	}
	return written, e.store.MarkIssueMoved(ctx, tx, written.Key, e.now())
}
