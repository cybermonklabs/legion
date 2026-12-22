package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func needsDone(stored *record.StoredPlan, task record.PlanTask, bindings map[string]record.SubWorkflow) bool {
	for _, need := range task.Needs {
		row, ok := stored.TaskOf(need)
		if !ok {
			return false
		}
		if binding, bound := bindings[need]; bound && !binding.View {
			if !record.TaskWorkReady(stored, need, bindings) {
				return false
			}
			continue
		}
		if !stored.TaskAttestations && row.State != record.TaskDone || stored.TaskAttestations && !stored.PassedFor(task.Task, row) {
			return false
		}
	}
	return true
}

func readyToStart(stored *record.StoredPlan, row record.PlanTask, bindings map[string]record.SubWorkflow) bool {
	if row.State != record.TaskWaiting || !needsDone(stored, row, bindings) {
		return false
	}
	if binding := bindings[row.Task]; !binding.View && binding.Started && len(stored.Steps[row.Task]) == 0 {
		return false
	}
	if row.PartOf == "" {
		return true
	}
	group, ok := stored.TaskOf(row.PartOf)
	return ok && group.Place.Started()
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
// done, in task id order. It runs at first-phase promotion (trigger TriggerGateOpened), at
// each move of a task to done (transition, on that move's trigger, and StartReady, after the
// workflow core's move of a task past its last step), and after each version of the
// plan taken once the work started (afterVersion, on none). cause is what made the tasks ready, as
// a start that open children hold names it (childrenHold.Cause): the task that passed its last
// step, or the version. No setting bounds how many tasks run at one time: the plan bounds it with
// each task's needs, so tasks that need nothing of each other start in one transaction.
//
// While a task of the issue verifies (CoreEvents.TaskVerifies: the task the issue's verifying stands
// over, while its close waits), it starts nothing, whichever caller asks: a task it started would run
// at the generation whose work ended. Only an issue whose own state is verifying reads a task so, so
// the read is made only there, and only once some task is ready.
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
// First-phase promotion checks the child hold in admission, so this path does not repeat that
// read. Every other start is the first step of a run already
// under way, a phase start as a restart's is (startAtFirstStep): where an open Dispatch child of
// the issue holds it (childrenHoldingStart, on the pull request of the task), the task moves to its
// first step all the same and the issue waits in awaiting_children holding that start in its place
// (holdFirstStep), so no role of the task starts while the parent waits, and the return starts it
// (ReturnFromChildren).
//
// At first-phase promotion the run's plan node is written once, after the first task's status and
// before its start (writePlanOn), holding each task of the plan as that start left it (walksOf).
// The architect is told once, after that start (noticeFor). If only step-less references start,
// the plan is written without a parent step or notice. A promotion that starts nothing writes neither.
// Each task's scope is read on stored as the writes before it left it (TaskScope.plan), so a ready
// start reads the plan twice: where the start gives the task its branch (startTaskCopy) and where
// it writes the issue and its status (arrive's tasksStanding).
//
// On a next change, first-phase promotion makes each task's first start name each reason the change
// carries, whatever its kind (carriedByChange, withChangeReasons, D7), as transition's start names
// them on a run with no plan rows. Every first start names the reason its own task kept while
// waiting at no act (waitAtNoAct), and the reported defects the generation carries for that task
// from a return (carriedForTask, withCarried), read from the record: a restart that waited for
// unfinished needs, and a later restart after a stop of the waiting task, both name them. A sibling
// names none, and first-phase promotion names none twice, since the change's carry names no task.
// A child wait keeps that same disclosure.
func (e *Engine) startReady(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, trigger TriggerKind, cause string) error {
	if stored == nil {
		return nil
	}
	if binding, found, err := e.store.SubWorkflowOf(ctx, tx, issue.Key); err != nil || found && !binding.View && !binding.Started {
		return err
	}
	bindings, err := record.TaskBindings(ctx, tx, e.store, stored)
	if err != nil {
		return err
	}
	var ready []string
	for _, row := range stored.Tasks {
		if readyToStart(stored, row, bindings) {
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
	// opening holds until the first task of this promotion has written the plan node and
	// the notice, each once.
	opening := trigger == TriggerGateOpened
	var startedReference bool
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
	// too, the hold of a start, so the next task reads both as written.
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
	mark := issue.WorkStart
	readDesign := opening && mark.ReportedByArchitect() && mark.Generation == issue.Generation
	var report string
	queueParts := func(group string) {
		for _, row := range stored.Tasks {
			if row.PartOf == group && readyToStart(stored, row, bindings) && !slices.Contains(ready, row.Task) {
				ready = append(ready, row.Task)
			}
		}
	}
	for i := 0; i < len(ready); i++ {
		id := ready[i]
		if binding, bound := bindings[id]; bound && !binding.View {
			if !binding.Started {
				if err := e.store.MarkSubWorkflowStarted(ctx, tx, binding.Child); err != nil {
					return err
				}
			}
			if len(stored.Steps[id]) == 0 {
				startedReference = true
				continue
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
		// The reason and person's re-admission this task kept at no act (waitAtNoAct), read before
		// its arrival or child hold moves it to its first step and clears them.
		var startReason string
		var readmission *record.Readmission
		if row, ok := stored.TaskOf(id); ok {
			startReason = row.StartReason
			readmission = row.Readmission
		}
		startReason = withChangeReasons(withCarried(startReason, carriedForTask(open, s.issue, id)), carried)
		if trigger != TriggerGateOpened {
			holding, _, err := e.childrenHoldingTaskStart(ctx, tx, s, steps[0])
			if err != nil {
				return err
			}
			if len(holding) > 0 {
				if err := e.holdFirstStep(ctx, tx, s, steps[0], cause, startReason, holding, readmission); err != nil {
					return err
				}
				if err := readAgain(); err != nil {
					return err
				}
				queueParts(id)
				continue
			}
		}
		from, moved, err := e.arrive(ctx, tx, &s, trigger, steps[0], firstPlace, nil, record.PhaseRow{}, nil, "")
		if err != nil {
			return err
		}
		written, stored = moved, s.plan
		if len(s.walk.Steps) > 0 && s.walk.Steps[0].Role == "sub-owner" {
			queueParts(id)
		}
		// The role the start starts, read after arrive, on the walk moveTask moved to the task's
		// first step: the role that step names (Walk.endingRole), at step a role the issue's plan
		// defines, as transition reads the role it starts.
		role := s.walk.endingRole(steps[0])
		if err := e.clearHandoff(ctx, tx, s.issue, s.walk, role); err != nil {
			return err
		}
		if opening {
			if err := e.writePlanOn(ctx, tx, s.issue, stored); err != nil {
				return err
			}
		}
		startsWorker := role != "" && role != claim.RoleArchitect
		if readDesign && startsWorker {
			readDesign = false
			design, err := e.store.WorkStartOf(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if design != nil {
				intro := fmt.Sprintf(" Design completion by %s (session %q, generation %d). Its report follows as the architect wrote it, ",
					design.Claim, design.Session, design.Generation)
				report = fencedStartReport(intro, "text", string(design.Claim), design.Summary, design.Report)
			}
		}
		start := record.WaitedStart{StepWaitFrom: from, StartReason: startReason, Readmission: readmission}
		if startsWorker {
			start.StartReport = report
		}
		if err := e.start(ctx, tx, s, role, start, firstStartPull); err != nil {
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
	if opening && startedReference {
		return e.writePlanOn(ctx, tx, written, stored)
	}
	return nil
}

// holdFirstStep holds the start of s's task's first step, of the phase first, for open, the open
// Dispatch children of s's issue that hold it, in the caller's transaction, as the transition's
// guard holds the start its row chose (holdForChildren): the task, which waits for that step, moves
// to it, running (moveTask), and the issue moves to awaiting_children in place of the start
// (awaitChildren), holding it on the task's row with the task the step's worker would have been
// given, composed with its disclosure reason and naming no pull request of its own, beside the
// row the first-start rule resolves (resolvedFirst), which the return's run, start commit and
// snapshot use. The cause says what made the task ready, and readmission names the person's
// re-admission kept on the task's row (waitAtNoAct). No role starts, and no step ends.
func (e *Engine) holdFirstStep(ctx context.Context, tx pgx.Tx, s TaskScope, first phase.Phase, cause, reason string, open []record.OpenChild,
	readmission *record.Readmission) error {
	from := s.at()
	moved := s
	if err := e.moveTask(ctx, tx, &moved, first, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
		return err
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
