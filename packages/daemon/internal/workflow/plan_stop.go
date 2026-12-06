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

// stopTask stops s's task where it stands, in the caller's transaction, or answers why the task
// cannot stop there (stopRefusal) and writes nothing. Every stop of a task comes here, so
// no stop writes a hold the record cannot hold. A run with no plan rows stands before its first step,
// the one place taskStopped stops such a run: once the stop is judged, the plan that step would walk
// is settled (planFirstStep), the newest plan its owner gave or the project's default steps, and the
// task stops there, standing stopped before its first step (waitForFirstStep brings it back).
//
// The stop itself: the end of the step the copy stands in is named as end says (nameEnd), which
// the fact's settle writes, since the stopped task stands in no step (standingStep reads its plan's
// hold), the task keeps its place and becomes stopped with why (record.Store.StopTask), and the
// task's copy is held from the phase that place derives for the stopped task
// (record.HoldTaskStopped), as a failed claim's hold is written (claimFailed); the issue is written
// where its tasks then put it (putScope): held for the stop only while no other task runs, so the
// stop of one task of several holds the tasks that need it, which wait for it (startReady), and
// each other task goes on. A stop that puts the issue in held records the moment its hold began
// where the issue was not held already (holdBegan). The hold keeps the task's place (moveTask) and
// the slot of the phase it is from (record.KeepsSlot reads record.StandsAt), and it writes no
// Dispatch status, since held has none (PhaseStatus). The process of the task's own step is stopped
// with its session kept (the op step_stop, whose source is the daemon's, said as its reason), on
// the role of that step read on the task's copy (StoppedStepRole) and the claim of the agent that
// works it (stoppedStepClaim), except for accepting, whose architect is the owner itself and runs
// no process of Legion's for the step, a phase no role works, and a claim another task's step holds
// (stopLeavesClaim): a stop of one task suspends no claim that another task's step runs on. The
// task's state is the caller's to have read: a task done or left is no task to stop
// (StopTask refuses it).
func (e *Engine) stopTask(ctx context.Context, tx pgx.Tx, s TaskScope, why, said string, end StepEnd) (*intake.Refusal, error) {
	if refusal := stopRefusal(s.issue, s.walk.taskID()); refusal != nil {
		return refusal, nil
	}
	if !s.walk.Stored {
		if err := e.planFirstStep(ctx, tx, s.issue); err != nil {
			return nil, err
		}
		// The scope of the stopped task of the plan the first step settled.
		var err error
		if s, err = e.scopeOf(ctx, tx, s.issue, s.walk.taskID()); err != nil {
			return nil, err
		}
	}
	from := record.StandsAt(s.issue)
	// Whether the task's step waited for its agent (record.StepWaitAgent), read before the stop
	// ends that wait: such a step's act never ran on its claim (stopLeavesClaim).
	waited := s.walk.Wait == record.StepWaitAgent
	if step, ok := standingStep(s.walk, s.issue); ok {
		if err := e.nameEnd(ctx, s.issue, step, end); err != nil {
			return nil, err
		}
	}
	if err := e.store.StopTask(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, why); err != nil {
		return nil, err
	}
	// Where the issue stood before the stop, which holdBegan reads: the record's own phase, not the
	// copy's, since the copy of a task that waits stands at admitted while another task's stop
	// holds the issue.
	stood, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if stood == nil {
		return nil, fmt.Errorf("stop task %s of %s: the record holds no such issue", s.walk.Task, s.issue.Key)
	}
	left := stood.Phase
	s.walk.State, s.walk.StoppedReason = record.TaskStopped, why
	s.issue.Phase, s.issue.Hold = phase.Held, &record.Hold{From: from, Reason: record.HoldTaskStopped}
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
	if standsHeld(written) {
		if err := e.holdBegan(ctx, tx, issue.Key, left); err != nil {
			return nil, err
		}
	}
	e.logOnCommit(ctx, "workflow: a task is stopped", "issue", issue.Key, "tree", issue.Tree, "task", w.Task, "from", from, "reason", why)
	role, err := StoppedStepRole(ctx, e.store, tx, issue)
	if err != nil || role == "" {
		return nil, err
	}
	if left, err := e.stopLeavesClaim(ctx, tx, s, written, waited); err != nil || left {
		return nil, err
	}
	stops, err := e.stoppedStepClaim(ctx, tx, s, role)
	if err != nil {
		return nil, err
	}
	return nil, e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: role, Claim: stops,
		Generation: issue.Generation, Reason: said})
}

// stopLeavesClaim says whether the stop of s's task leaves the claim its step runs on to another
// task's step, so the stop suspends nothing: a stop of one task suspends no claim that another
// task's step holds. One claim serves each role of an issue, and the agent named for its role and
// an agent of that role with no name (record.NameAgents) run their steps on the role's one claim
// (record.ActClaim), one act at a time (waitForAgent). On the claim of the act at the place of s's
// task (waitClaimOf), with written the issue as the stop left it:
//
//   - Another task's step runs on the claim: s's task's step waited for its agent (waited,
//     record.StepWaitAgent), so its act never ran there and the claim's process works the other
//     step's act; or another task's running step occupies the claim beside s's (claimBusyIn over
//     the running steps the stop left, which hold no step of the stopped task), held or not, which
//     only a run from before one act at a time per claim holds. The stop leaves the claim to that
//     step and suspends nothing. What the stopped task alone had queued goes undelivered where it
//     is run, since a stopped task runs no step: its start (record.Issue.HoldsStart, the outbox's
//     start) and its delivery (record.PhaseHolds).
//   - Another task's step waits for the claim: s's task's act ran on it, and its process works
//     that act still, so the stop suspends the claim (step_stop) to end it, and the fact's settle
//     hands the claim to the step that waited longest (handOn), whose start is queued after the
//     step_stop and resumes the claim the daemon's own suspension holds (a suspension the daemon
//     made holds no start, supervise's SuspendSource.Holds). The outbox runs the issue's supervise
//     rows on its lifecycle lane one at a time, and a step_stop that runs after a newer start, as a
//     retried one can, acts no more (StopActs), so the waiting step gets the claim with its own task
//     and keeps it in either order, and no suspension outlives the stop. A stop that suspended
//     nothing would leave the stopped task's turn running on the claim, working a stopped task's
//     act, with the waiting step's task queued behind it.
//   - No other task's step uses the claim: the stop suspends it, the claim of s's task's step
//     alone, as it does for a plan of one task.
//
// A run with no plan rows, whose one task is s's, and an act of the key owner, which runs on no
// worker's claim, leave no claim to another task's step.
func (e *Engine) stopLeavesClaim(ctx context.Context, tx pgx.Tx, s TaskScope, written record.Issue, waited bool) (bool, error) {
	act, keyed := waitClaimOf(&s.walk, s.walk.Place)
	if !keyed {
		return false, nil
	}
	if waited {
		return true, nil
	}
	running, err := e.store.RunningSteps(ctx, tx, written)
	if err != nil {
		return false, err
	}
	_, busy := claimBusyIn(running, written, s.plan, act, s.walk.taskID())
	return busy, nil
}

// stoppedStepClaim is the claim the step_stop of s's stopped task names beside role, the role of
// its step (StoppedStepRole), where the stop suspends a claim at all (stopLeavesClaim): the claim
// of the agent that works that task's step, read from role's phases row at the task's own place
// (phaseRowIn, record.StepClaim), named only where it is not role's own token
// (record.SuperviseClaimNamed). So a stop of a task whose step a keyed agent works on the claim of
// another role reaches that claim, and a stop of a task whose step the role's own claim works
// names none. The row is the task's own, never the role's latest row of any task, which can be
// another task's step of the same role. s is the stopped task's copy, which stands held for its
// stop from the phase of its place.
func (e *Engine) stoppedStepClaim(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	rows, err := e.store.Phases(ctx, tx, s.issue.Key)
	if err != nil {
		return "", err
	}
	token, err := record.StepClaim(project, s.issue.Key, phaseRowIn(rows, s.issue, s.walk, role))
	if err != nil {
		return "", err
	}
	return record.SuperviseClaimNamed(project, s.issue.Key, role, token)
}

// StoppedStepRole is the role whose process the stop of issue's task stopped (stopTask's
// step_stop): the role that works the step the task stands at while a task-stopped hold holds the
// issue (record.Store.StoppedStep, read in tx on s, since a stopped task's step is no running
// step), at step the role of the deployment that runs it, and no role for an issue held for any
// other reason or not held, for a stop at no act, and for a stop at accepting, whose architect is
// the owner itself and runs no process of Legion's for the step. The stop reads it on the stopped
// task's own copy, which stands held for the stop whatever other task keeps the issue standing in
// a phase of its own; the issue itself stands so only while no other task runs. That role starts
// again only when its task does: a later version of the plan that starts the task again, or a
// person's todo on a stopped root, clears the hold in the same write that queues the role's start
// (startAtFirstStep), and every other start of that role while its step stays stopped finishes
// without acting where every start of a role is run (the daemon outbox's start, which reads the
// roles of every stopped step of the run, StoppedStepRoles).
func StoppedStepRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, error) {
	stopped, ok, err := s.StoppedStep(ctx, tx, issue)
	if err != nil || !ok || stopped.Role == claim.RoleArchitect {
		return "", err
	}
	return stopped.Role, nil
}

// StoppedStepRoles is the role of each stopped task's step of issue's run, in task id order, each
// role once, whatever the issue's own hold: a task stopped beside another task that runs leaves the
// issue standing in that task's phase, unheld, and its step is still stopped. It reads the run's
// plan (record.HeldTasks, a stopped task's own hold from the phase of its place, and the role of its
// step there), and leaves out a stop at no act, whose task stands at no step, and a stop at
// accepting, whose architect is the owner itself and runs no process of Legion's for the step. A
// run with no plan rows holds no task of its own, so for it this is the step its issue's
// task-stopped hold ended (StoppedStepRole). The outbox's start of a role reads it (the daemon
// outbox's start), so no start of a stopped step's role brings that role back while it has no
// step that takes work.
func StoppedStepRoles(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) ([]claim.Role, error) {
	stored, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		role, err := StoppedStepRole(ctx, s, tx, issue)
		if err != nil || role == "" {
			return nil, err
		}
		return []claim.Role{role}, nil
	}
	var roles []claim.Role
	for _, held := range record.HeldTasks(issue, stored) {
		if held.Stopped && held.Role != "" && held.Role != claim.RoleArchitect && !slices.Contains(roles, held.Role) {
			roles = append(roles, held.Role)
		}
	}
	return roles, nil
}

// heldStepRole is the role of the step that works issue at the phase it works
// (record.Issue.WorkingPhase: the phase its hold is from while it is held): of a copy of the issue
// read for one task (record.Issue.ViewTask), that task's running step there, else the first of the
// roles that work issue there (record.WorkingRoles: its running step there, or the step its
// stopped task's stop ended), and where no step stands there, the role of that phase (RoleFor).
// Every step of a plan of one task is its one task's, so its copy reads the first of them, as the
// issue itself does. It is the role a held issue's notice names (HeldNotice) and a retry starts
// again (retryPhase), which of a plan of several tasks is the role of the held task's own step,
// whatever other task works a step of the same phase.
func heldStepRole(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (claim.Role, error) {
	at := issue.WorkingPhase()
	if issue.ViewTask != "" {
		for _, step := range issue.RunningAt(at) {
			if step.Task == issue.ViewTask {
				return step.Role, nil
			}
		}
	}
	roles, err := record.WorkingRoles(ctx, s, tx, issue, at)
	if err != nil || len(roles) == 0 {
		return RoleFor(at), err
	}
	return roles[0], nil
}

// stopRefusal is the refusal of a stop of task of issue where issue stands, and nil where the
// stop's hold can stand there. No hold is from awaiting_person or awaiting_children: the issues
// table refuses such a hold (issues_held_from_check). A root that waits on a person before its
// first step stands in awaiting_person, and the table refuses a wait's columns outside it
// (issues_awaiting_shape), so its task cannot stop there, and the owner changes it with a later
// version of its plan, or stops it once the person has answered (TaskAwaitsPerson). The task of a
// parent that waits in awaiting_children cannot stop there either (WAITING_ON_CHILDREN). The
// owner's stop_task there is refused before it comes this far, with the open children named
// (waitingRefusal), so this refusal, which reads no children, answers a stop the daemon makes
// itself: at its boot, a parent may wait there with no child of it open, until the next admission
// pass takes it back (ReturnFromChildren). Every other place an issue of the workflow stands is
// one a hold is from, held itself among them, since a held issue's place is the phase its hold is
// from (record.StandsAt).
func stopRefusal(issue record.Issue, task record.TaskID) *intake.Refusal {
	at := record.StandsAt(issue)
	if at == phase.AwaitingPerson {
		return intake.TaskAwaitsPerson(issue.Key, task.String())
	}
	if at == phase.AwaitingChildren {
		return refused(waitingOnChildren, fmt.Sprintf("%s waits in awaiting_children, which no hold is from, so Legion cannot stop task %s there. This stop changed nothing.",
			issue.Key, task)).Refusal
	}
	return nil
}

// stopUnreturned stops s's task, whose step standing in its copy's phase failed with no step
// before it of the type implementation to take its work back (returnTarget), as stop_task
// stops it (stopTask), its step ending as end says; and tells the task's owner once, in a notice
// of kind task-stopped whose reason names the task and the step. No return happened, so no pass,
// pair, round or hook is counted. A failed step stands in the phase of its role, where a hold
// always stands, so the stop's refusal is an error.
func (e *Engine) stopUnreturned(ctx context.Context, tx pgx.Tx, s TaskScope, end StepEnd) error {
	issue, w := s.issue, s.walk
	place, _ := w.placeIn(issue.Phase)
	why := fmt.Sprintf("step %d (%s) failed and no earlier step of the type implementation can take the work", place.Position, w.Steps[place.Position-1].Role)
	said := fmt.Sprintf("task %s of %s was stopped: %s", w.Task, issue.Key, why)
	refusal, err := e.stopTask(ctx, tx, s, why, said, end)
	if err != nil {
		return err
	}
	if refusal != nil {
		return fmt.Errorf("stop task %s of %s after its failed step: %s", w.Task, issue.Key, refusal.Message)
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "task-stopped", Role: claim.Role(w.Steps[place.Position-1].Role), Phase: issue.Phase, Reason: said})
}

// taskStopped is the owner's stop_task of one task of a recorded issue: the task stops where it
// stands, in the fact's own transaction, as stopTask stops it, its running step ending stopped,
// with the reason that its owner stopped it, and each other task of its plan goes on, the tasks
// that need it waiting for it. The architect the issue's notices reach is told in a task-stopped
// notice that names the architect that made the call (Notice.StoppedBy): the daemon's notice
// executor publishes it only where that is another claim, since the caller is answered by its own
// call. Where tasks of the plan need the stopped task and are neither done nor left
// (tasksWaitingOn), the notice names them and says that each other task goes on; a plan of one
// task has no such task, so its notice says nothing of them.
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
	// The stopped task is read on its own scope (scopeOrNoPlan), whatever the plan's count of tasks;
	// a run with no plan rows is its issue (noPlanScope).
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	task, _ := record.TaskOf(fact.Task)
	target, onPlan := scopeOrNoPlan(*issue, stored, task)
	if !onPlan {
		var tasks []string
		for _, task := range stored.Tasks {
			tasks = append(tasks, task.Task)
		}
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, tasks)}, nil
	}
	switch {
	case !target.walk.Stored && beforeItsWork(*issue):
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
		target.walk.Task = fact.Task
	case !target.walk.Stored:
		return intake.Result{Refusal: intake.TaskNotFound(issue.Key, fact.Task, nil)}, nil
	case target.walk.State == record.TaskStopped:
		return intake.Result{}, nil
	}
	w := target.walk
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
	from := record.StandsAt(target.issue)
	why := fmt.Sprintf("task %s of %s was stopped by its owner", w.Task, issue.Key)
	refusal, err := e.stopTask(ctx, tx, target, why, why, stepStopped)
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
	switch waiting := tasksWaitingOn(stored, w.taskID()); len(waiting) {
	case 0:
	case 1:
		notice.Reason += fmt.Sprintf(". Task %s needs it and waits; each other task goes on.", waiting[0])
	default:
		notice.Reason += fmt.Sprintf(". Tasks %s need it and wait; each other task goes on.", strings.Join(waiting, ", "))
	}
	return intake.Result{}, e.notice(ctx, tx, issue.Key, notice)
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
// the new task of a later version, waiting at no act.
//
// Where its work ran (record.TaskPlace.Started) its pass is raised, so a completion of this run
// takes a key of its own (the completion key names the task and its pass), and no pair, round or
// hook is counted, since no step failed; a task stopped before its first step went out, and a new
// task, keep their counts. Where a task it needs is not done, it waits at no act, its stop's reason
// gone (moveTask), and starts when its needs are done (startReady); the issue stands where its tasks
// then put it (putScope). Else it takes its branch (startTaskCopy: the one it was given at its first
// start, or its first), the hold is cleared, the task runs at step 1 with its stop's reason gone
// (moveTask), and the issue stands where its tasks then put it (putScope): for a task alone, the
// phase of step 1. The Dispatch status of that phase is queued over the status Dispatch shows, not
// through Engine.status: a hold changes no status, so the record still reads the status of the phase
// the hold is from (releaseHeldRoot says the same of a release). Step 1's role is started at a
// raised entry (start), which writes the start of its step, and its entry counts as a move back,
// since it asks for the work again from the first step. The step the task stood in ended when it
// stopped (stopTask), so none is ended here. After the start, the restart does what a move does
// after its start: it queues the reconcile of the tree's news (queueMovedNews), and it acts on the
// pull request's merge forward as a move from the phase the hold is from into step 1's phase does
// (mergeForwardOnEntry), so a restart into implementing drops
// an ask made before the hold, which would otherwise hold back every later ask of its head
// (mergeForward asks once for each head). The act is task_restarted, which the log line names: no
// row of the table moves a held issue.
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
func (e *Engine) startAtFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, reason string) error {
	steps := s.walk.steps()
	if !s.walk.Stored || len(steps) == 0 {
		return fmt.Errorf("restart task %s of %s: its line %v holds no first step", s.walk.Task, s.issue.Key, s.walk.Line)
	}
	row, ok := s.plan.TaskOf(s.walk.taskID())
	if !ok {
		return fmt.Errorf("restart task %s of %s: its plan holds no such task", s.walk.Task, s.issue.Key)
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
	if err := e.moveTask(ctx, tx, &s, first, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
	}
	s.issue.Hold, s.issue.Status = nil, status
	moved := s.issue
	changing, err := e.carriedByChange(ctx, tx, moved, firstChangeStep(s))
	if err != nil {
		return err
	}
	begun := record.WaitedStart{StartReport: startReport(moved, record.PhaseRow{}, pr),
		StartReason: withChangeReasons(reason, changing), StepWaitFrom: phase.Held, StartMovedBack: true}
	if len(open) > 0 {
		at, err := e.standingPart(ctx, tx, s, nil)
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a stopped task's restart at its first step waits on the issue's open Dispatch children", "issue", issue.Key,
			"tree", issue.Tree, "task", s.walk.Task, "act", "task_restarted", "from", from, "holds", first, "reason", reason)
		waiting := s
		waiting.issue.Phase = from
		return e.awaitChildren(ctx, tx, waiting, childrenHold{Start: first, Task: startTaskOf(begun, moved, at), Cause: reason, Open: open})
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
	if _, err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
		return err
	}
	if err := e.start(ctx, tx, s, role, begun); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
		return err
	}
	return e.mergeForwardOnEntry(ctx, tx, s)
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
	written, err := e.waitAtNoAct(ctx, tx, &s)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task stopped before its first step waits for that step again", "issue", written.Key, "tree", written.Tree,
		"task", s.walk.Task, "act", "task_released", "to", s.issue.Phase, "reason", reason)
	return nil
}

// waitAtNoAct ends the stop of s's task into a wait at no act, in the caller's transaction, and
// answers the issue as written: the task waits again with its stop's reason gone (moveTask), the
// hold is cleared, the issue is written where its tasks put it (putScope), and its leaving held is
// marked as a movement (the rule in dispatchIssue). Its callers each log their own act:
// waitForFirstStep, and startAtFirstStep for a task a need of which is not done.
func (e *Engine) waitAtNoAct(ctx context.Context, tx pgx.Tx, s *TaskScope) (record.Issue, error) {
	if err := e.moveTask(ctx, tx, s, phase.Admitted, record.TaskPlace{}, record.TaskWaiting); err != nil {
		return record.Issue{}, err
	}
	s.issue.Hold = nil
	written, err := e.putScope(ctx, tx, s)
	if err != nil {
		return record.Issue{}, err
	}
	return written, e.store.MarkIssueMoved(ctx, tx, written.Key, e.now())
}
