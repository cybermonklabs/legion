package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

// ready has the workflow core select each task of issue that the trigger source made ready and
// start it (CoreEvents.Ready), in the caller's transaction: the gate's opening (gateOpened, on
// TriggerGateOpened), a version of the plan taken once the work started, after its stopped tasks
// (afterVersion), the engine's own move of a task past its last step (transitionReporting, on that
// move's trigger, naming the task and the role of its last step), and a restart that left its task
// waiting for its needs (releaseHeldRoot). cause is what made the tasks ready, as a start that open
// children hold names it (childrenHold.Cause). The core decides which tasks are ready
// (coreworkflow.NeedsDone, in task key order), which first step is lost, and which start open
// children hold; its carrier writes each start through WriteReadyStart. A move of the core's own
// past a task's last step selects its ready tasks in the same step, and raises nothing here. An
// issue the core holds for its plan's unrecorded needs starts nothing (pastTheSinksHold).
func (e *Engine) ready(ctx context.Context, tx pgx.Tx, issue record.Issue, source coreworkflow.ReadySource, trigger TriggerKind,
	completed string, role claim.Role, cause string) error {
	return pastTheSinksHold(e.coreEvents.Ready(ctx, tx, issue.Key, coreworkflow.Ready{Generation: int64(issue.Generation), Source: source,
		CompletedTask: completed, CompletedRole: string(role), Trigger: string(trigger), Cause: cause}))
}

// FirstStepLost says whether task's first step, on stored, the plan of issue's generation, names a
// role of the plan whose model the engine's deployment no longer lists (Walk.lostAt at step 1): the
// workflow core's loader reads it for a task waiting for its needs, and the core stops such a task
// instead of starting it (coreworkflow.ReadyStop).
func (e *Engine) FirstStepLost(issue record.Issue, stored *record.StoredPlan, task string) bool {
	s, ok := scopeOn(issue, stored, task)
	if !ok {
		return false
	}
	_, lost := s.walk.lostAt(record.TaskPlace{Kind: record.PlaceStep, Position: 1}, e.cfg.Deployment)
	return lost
}

// WriteReadyStart writes op, one operation of a ready task's first start the workflow core
// selected, on stored, the plan of issue's generation as the core's carrier read it, in the caller's
// transaction. It judges nothing: which task is ready, whether its first step is lost, and whether
// open children hold its start are the core's (coreworkflow.ReadyOp). Each operation reads the
// task's scope on stored, so the plan is read by the start alone: where it gives the task its branch
// (startTaskCopy) and where it writes the issue and its status (arrive's tasksStanding).
//
//   - ReadyStop stops the task at its first step, whose role's model the deployment no longer lists,
//     where it stands (stopLostRole), as a move into such a step stops its task: no branch, join or
//     worker, and the owner is told once.
//   - ReadyPrepare gives the task its branch (startTaskCopy: the issue's own for the first task of
//     the generation, else its slug's), then has the core decide its first start on the record as
//     that write left it (CoreEvents.ReadyFirstStart).
//   - ReadyHold moves the task to its first step and holds that start for the open children the
//     core named (holdFirstStep), so no role starts and no join is queued while the parent waits;
//     where the core names the first join (op.Join), the step waits for it (joinFirst), and the
//     return out of the children's wait queues it.
//   - ReadyStart does what the move out of admitted does (transition): the task arrives at its first
//     step, running (arrive: the Dispatch status of the phase its tasks then put the issue in, the
//     move, the issue's write, its movement and the run's start), its step waits for the first join
//     of its needs where the core names it (op.Join: the task works on a branch of its own or needs
//     a task, joinFirst), the step's role is started (start, which queues that join first and
//     starts no worker before it ends), the reconcile of the tree's news is queued
//     (queueMovedNews), and the workflow core's merge forward follows the start: the engine raises
//     the entry's observation (raiseEntry, EntryApplied{first_start}). No first start names a pull
//     request.
//
// At the gate's opening the run's plan node is written once, after the first task's status and
// before its start (writePlanOn), holding each task of the plan as that start left it (walksOf),
// and the architect is told the gate's opening once, after that start (noticeFor), so the rows
// read status, node, start, notice for every plan; the core marks that first start (Opening), and
// a gate that starts no task writes neither.
//
// Every first start names the reason its own task kept while waiting at no act (waitAtNoAct), the
// reported defects the generation carries for that task from a return (carriedForTask,
// withCarried), and at the gate's opening of a next change each reason the change carries
// (carriedByChange, withChangeReasons, D7), read from the record. A restart's operations are
// writeRestart's.
func (e *Engine) WriteReadyStart(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, op coreworkflow.ReadyOp) error {
	s, ok := scopeOn(issue, stored, op.Task)
	if !ok {
		return fmt.Errorf("start task %s of %s: its plan holds no such task", op.Task, issue.Key)
	}
	first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	switch {
	case op.Origin == coreworkflow.ReadyFromRestart:
		return e.writeRestart(ctx, tx, s, op)
	case op.Act == coreworkflow.ReadyStop:
		return e.stopLostRole(ctx, tx, s, first, stepStopped)
	case op.Act == coreworkflow.ReadyPrepare:
		if err := e.startTaskCopy(ctx, tx, &s); err != nil {
			return err
		}
		return e.coreEvents.ReadyFirstStart(ctx, tx, issue.Key, coreworkflow.ReadyFirstStart{Task: op.Task, Origin: op.Origin,
			Source: op.Source, Trigger: op.Trigger, CompletedRole: op.CompletedRole, Cause: op.Cause, Opening: op.Opening}, record.TaskPlace{})
	}
	steps := s.walk.steps()
	if len(steps) == 0 {
		return fmt.Errorf("start task %s of %s: its line %v holds no first step", op.Task, issue.Key, s.walk.Line)
	}
	trigger := readyTrigger(op)
	reason, readmission, err := e.readyReason(ctx, tx, s, trigger)
	if err != nil {
		return err
	}
	switch op.Act {
	case coreworkflow.ReadyHold:
		return e.holdFirstStep(ctx, tx, s, steps[0], op.Join, op.Cause, reason, openChildrenOf(op.Children), readmission)
	case coreworkflow.ReadyStart:
	default:
		return fmt.Errorf("start task %s of %s: the workflow core named no operation %q of a first start", op.Task, issue.Key, op.Act)
	}
	from, _, err := e.arrive(ctx, tx, &s, trigger, steps[0], first, nil, record.PhaseRow{}, nil, "")
	if err != nil {
		return err
	}
	if op.Join {
		if err := e.joinFirst(ctx, tx, &s); err != nil {
			return err
		}
	}
	// The role the start starts, read after arrive, on the walk moveTask moved to the task's first
	// step: the role that step names (Walk.endingRole), at step a role the issue's plan defines, as
	// transition reads the role it starts.
	role := s.walk.endingRole(steps[0])
	if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
		return err
	}
	if op.Opening {
		if err := e.writePlanOn(ctx, tx, s.issue, s.plan); err != nil {
			return err
		}
	}
	// The first start of a task names no pull request, as the move out of admitted never named
	// one, and no report (firstStartPull), though its step's record still starts at the task's
	// head.
	if err := e.start(ctx, tx, s, role, record.WaitedStart{StepWaitFrom: from, StartReason: reason, Readmission: readmission}, firstStartPull); err != nil {
		return err
	}
	if err := e.queueMovedNews(ctx, tx, s.issue); err != nil {
		return err
	}
	if op.Opening {
		if err := e.notice(ctx, tx, s.issue.Key, noticeFor(TriggerGateOpened, s.issue, from, steps[0], record.PhaseRow{}, "", "")); err != nil {
			return err
		}
	}
	return e.raiseEntry(ctx, tx, s, coreworkflow.EntryFirstStart)
}

// readyTrigger is the trigger of the engine's table a first start names in the engine's journal:
// the gate's opening; for a move of the core's own past a task's last step, the trigger a completion
// of that step's role would be (coreTrigger); else the trigger the engine handed the core with the
// ready event, "" for a version or a restart.
func readyTrigger(op coreworkflow.ReadyOp) TriggerKind {
	switch op.Source {
	case coreworkflow.ReadyGate:
		return TriggerGateOpened
	case coreworkflow.ReadyCompletion:
		return coreTrigger("", record.PhaseRow{Role: claim.Role(op.CompletedRole)}, false)
	}
	return TriggerKind(op.Trigger)
}

// readyReason is what s's task's first start tells and keeps: the reason the task kept while
// waiting at no act, with the defects the generation carries for it and, at the gate's opening of a
// next change, the change's reasons; and the person's re-admission its row keeps (waitAtNoAct).
func (e *Engine) readyReason(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind) (string, *record.Readmission, error) {
	var reason string
	var readmission *record.Readmission
	if row, ok := s.plan.TaskOf(s.walk.Task); ok {
		reason, readmission = row.StartReason, row.Readmission
	}
	open, err := e.store.OpenDefects(ctx, tx, s.issue.Key)
	if err != nil {
		return "", nil, err
	}
	changing, err := e.carriedByChange(ctx, tx, trigger, s.issue)
	if err != nil {
		return "", nil, err
	}
	return withChangeReasons(withCarried(reason, carriedForTask(open, s.issue, s.walk.Task)), changing), readmission, nil
}

// openChildrenOf is the open children the workflow core named as the record names them.
func openChildrenOf(children []coreworkflow.OpenChild) []record.OpenChild {
	open := make([]record.OpenChild, len(children))
	for i, child := range children {
		open[i] = record.OpenChild{Key: child.Key, Status: child.Status, Cycle: child.Cycle}
	}
	return open
}

// joinFirst writes that the first step of s's task, where the first start's move just put it,
// running, waits for the first join of the task's needs (record.Store.WaitForJoin, at the next
// attempt), as the workflow core named for that start (coreworkflow.ReadyOp.Join): the start then
// queues the join's task_branch row before any worker (startWith, waitForJoin), and the end of the
// join starts the step. s's walk takes the wait, and s's issue the running steps read again
// (Engine.running), which leave out a step that waits: what reads them after (the merge forward's
// worker of a step, RunWorkerAt) finds no worker at that step.
func (e *Engine) joinFirst(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	since := e.now()
	attempt, err := e.store.WaitForJoin(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, since)
	if err != nil {
		return err
	}
	s.walk.Wait, s.walk.WaitSince, s.walk.JoinAttempt = record.StepWaitJoin, &since, attempt
	s.issue.Running, err = e.running(ctx, tx, *s)
	return err
}

// holdFirstStep holds the start of s's task's first step, of the phase first, for open, the open
// Dispatch children of s's issue that hold it, in the caller's transaction, as the transition's
// guard holds the start its row chose (holdForChildren): the task, which waits for that step, moves
// to it, running (moveTask), waiting for its first join where the workflow core named one (join,
// joinFirst), and the issue moves to awaiting_children in place of the start (awaitChildren),
// holding it on the task's row with the task the step's worker would have been given, composed with
// its disclosure reason and naming no pull request of its own, beside the row the first-start rule
// resolves (resolvedFirst), which the return's run, start commit and snapshot use. The cause says
// what made the task ready, and readmission names the person's re-admission kept on the task's row
// (waitAtNoAct). No role starts, no join is queued and no step ends.
func (e *Engine) holdFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, first phase.Phase, join bool, cause, reason string,
	open []record.OpenChild, readmission *record.Readmission) error {
	from := s.at()
	moved := s
	if err := e.moveTask(ctx, tx, &moved, first, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
	}
	if join {
		if err := e.joinFirst(ctx, tx, &moved); err != nil {
			return err
		}
	}
	pull, err := e.resolvedFirst(ctx, tx, moved, firstStartPull)
	if err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, moved, nil, pull)
	if err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a task's first step waits on the issue's open Dispatch children", "issue", s.issue.Key, "tree", s.issue.Tree,
		"task", s.walk.Task, "holds", first, "cause", cause)
	// The wait is written on the issue as the task stood, its task where the move put it.
	waiting := s
	waiting.walk = moved.walk
	return e.awaitChildren(ctx, tx, waiting, from, childrenHold{Start: first, Task: task(moved.issue, at, record.PhaseRow{}, reason), TaskPull: pull.snapshot(),
		Cause: cause, Open: open, Readmission: readmission})
}
