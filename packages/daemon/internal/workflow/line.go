package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Walk is the line of phases one task of an issue's run walks, and where that task stands on it. A
// run with plan rows (record.Store.Plan at the issue's generation) walks the line of each of its
// tasks' steps (record.Line): each step runs as the phase of its role, step for a role the
// deployment defines, then, where the task is the one that merges (Merges), Legion's own merge,
// with the retro beside it as a task of no phase, for a run whose record says it walks the retro
// beside the merge (RetroBesideMerge), and Legion's own retro and merge otherwise: a run whose row
// of run_retros holds retro_beside_merge false, as migration 20261201090000 wrote it on every row
// it found, walks that line to its end. A task that does not merge ends at its last step on both
// lines. A run with none, which is every issue that ran before plan rows existed, walks today's
// line, phase.Order, as the steps of the task default (todaysSteps), with Stored false, and its
// table is Table, row for row. A behaviour that differs from today reads Stored and
// RetroBesideMerge, and a line with no retro and no merge reads Merges too; the steps of every
// line are read the same way (placeOnWalk).
//
// Line and Steps are read only: an unstored walk's Line is phase.Order itself, and its Steps are
// todaysSteps itself.
type Walk struct {
	// Stored says whether the run has plan rows.
	Stored bool
	// Task is the id of the task: a task of the plan, or defaultTask where the run has none,
	// which is the task its steps are recorded under (StepID).
	Task string
	// Branch is the GitHub branch the task works on (record.PlanTask.BranchOf), whose working copy
	// each start of the task names (taskWorkingCopy); "" where the run has no plan rows, which
	// works on the issue's own branch.
	Branch string
	// Text is the text of the task's block (record.PlanTask.BlockText), which a step's worker is
	// told (standingPart); "" where the run has no plan rows.
	Text string
	// Steps are the task's steps, by place from 1: todaysSteps where the run has no plan rows.
	Steps []record.PlanStep
	// Needs are the tasks the task needs, each by its id (record.PlanTask.Needs), which the run's
	// plan node carries (planNode); nil where it needs none or the run has no plan rows.
	Needs []string
	// Line is the phases the task walks: one for each step, then, where the task merges, retro and
	// merging, or merging alone where RetroBesideMerge.
	Line []phase.Phase
	// Merges says whether the task is the task of the plan in force whose work is the issue's that
	// merges (record.StoredPlan.MergingTask, the one task no task needs), so its line ends with
	// Legion's merge, and its retro, whether on the line or beside the merge; a task another task
	// needs is done at its last step. It is true for a run with no plan rows and for a plan of one
	// task.
	Merges bool
	// RetroBesideMerge says the run walks the retro beside the merge (record.RunRetro's mark, read
	// with the plan: record.StoredPlan.RetroBesideMerge): the pass of the last step of its task that
	// merges moves the issue into merging, which gives the implementer the retro as a task of no
	// phase beside the merger (giveRetroBesideMerge). It is the run's, so every task of the run
	// reads it, and only the line of the task that merges differs by it (record.Line). It is false
	// for a run with no plan rows, which walks today's line.
	RetroBesideMerge bool
	// State and Place are where the task stands (record.PlanTask); zero where the run has no
	// plan rows, whose place is the issue's phase alone.
	State record.TaskState
	Place record.TaskPlace
	// StoppedReason is why a stopped task was stopped (record.PlanTask.StoppedReason), by its owner
	// or by a failed step; "" for a task that is not stopped.
	StoppedReason string
	// HoldReason is why a held task is held (record.PlanTask.HoldReason): "" for a failed claim,
	// record.HoldEscalated or record.HoldForChildren; "" for a task that is not held.
	HoldReason record.HoldReason
	// HeldStart is the start of the task that the open Dispatch children of its issue hold, where
	// the plan holds several tasks (record.PlanTask.HeldStart); zero where the task holds none and
	// where the run has no plan rows.
	HeldStart record.HeldStart
	// Wait and WaitSince are what the step at the task's place waits for before its start is
	// delivered, and since when (record.PlanTask.StepWait, StepWaitSince): none for a step whose
	// start was delivered, and its agent for a step whose agent does a step of another task
	// (Engine.start, waitForAgent). A step that waits stands in no step (standingStep): nothing of
	// it started. None where the run has no plan rows.
	Wait      record.StepWait
	WaitSince *time.Time
	// Version is the version of the plan in force (record.StoredPlan.Version): where the plan came
	// from, its document and its number, which the run's plan node names (planNode); zero where
	// the run has no plan rows.
	Version record.PlanVersion
}

// todaysSteps is the steps of the task default of a run with no plan rows, which walks today's
// line, phase.Order: the default steps of a project that names none (config.Project.RunsByDefault),
// never the configured project's, so such a run walks today's line whatever `default_steps` says,
// and its places, and the ids of its records, stay where the release before put them. They are
// read once.
var todaysSteps = planSteps("", 0, defaultTask, config.Project{}.RunsByDefault())

// todaysWalk is the walk of a run with no plan rows: the task default walking todaysSteps on
// today's line, phase.Order, which merges, with Stored false.
func todaysWalk() Walk {
	return Walk{Task: defaultTask, Steps: todaysSteps, Line: phase.Order, Merges: true}
}

// LineOf is the line of phases of the task of issue's run that stands where issue stands
// (Walk.Line, standingScopeOn), as store holds it in tx, and today's line for a run with no plan
// rows. It is the one order a reader outside the engine names the task's steps in, such as the news
// of an approved design, whose answer for an issue in accepting names the phases a move back
// reaches (acceptingAnswer).
func LineOf(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) ([]phase.Phase, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return todaysWalk().Line, err
	}
	s, err := standingScopeOn(issue, stored)
	return s.walk.Line, err
}

// readWalks is the walk of each task of issue's run as store holds it in tx (walksOf, over
// record.Store.Plan at the issue's generation), with the plan they were read from: nil, with
// today's walk alone, for a run with no plan rows. WriteIssue reads it; a scope reads the walk of
// its own task (walkOfTask). A plan any one of whose tasks is no walk of this release is refused
// (walkOfTask).
func readWalks(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (*record.StoredPlan, []Walk, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	walks, err := walksOf(issue.Key, stored)
	return stored, walks, err
}

// walksOf is the walk of each task of stored, the plan of the run of the issue keyed key, in task
// id order (record.StoredPlan.Tasks): today's walk alone for a run with no plan rows (todaysWalk).
// It is what the phase of an issue of several tasks is derived from (issuePhaseOfTasks). A plan
// any one of whose tasks is no walk of this release is an error (walkOfTask).
func walksOf(key string, stored *record.StoredPlan) ([]Walk, error) {
	if stored == nil {
		return []Walk{todaysWalk()}, nil
	}
	merging, _ := stored.MergingTask()
	walks := make([]Walk, len(stored.Tasks))
	for at, task := range stored.Tasks {
		w, err := walkOfTask(key, stored, task, merging)
		if err != nil {
			return nil, err
		}
		walks[at] = w
	}
	return walks, nil
}

// walkOfTask is the walk of task, a task of stored, the plan of the issue keyed key, whose task
// that merges is merging (record.StoredPlan.MergingTask), "" for none, on the line its run's record
// says the run walks (record.StoredPlan.RetroBesideMerge, walkLine). A task whose line holds two
// steps that run as step is no walk of this release and is refused (oneStepOfStep): no plan this
// release takes writes one (plan.Validate, plan.Supported).
func walkOfTask(key string, stored *record.StoredPlan, task record.PlanTask, merging string) (Walk, error) {
	w := Walk{Stored: true, Task: task.Task, Branch: task.BranchOf(key), Text: task.BlockText, Steps: stored.Steps[task.Task], Needs: task.Needs,
		Merges: task.Task == merging, State: task.State, Place: task.Place, StoppedReason: task.StoppedReason,
		HoldReason: task.HoldReason, HeldStart: task.HeldStart, Wait: task.StepWait, WaitSince: task.StepWaitSince,
		Version: stored.Version}
	w.walkLine(stored.RetroBesideMerge)
	if err := oneStepOfStep(w.Line, w.Steps); err != nil {
		return Walk{}, fmt.Errorf("walk %s at generation %d: %w", key, stored.Version.Generation, err)
	}
	return w, nil
}

// walkLine puts w, a walk with plan rows, on the line its run's record says the run walks
// (record.RunRetro.RetroBesideMerge): its steps then merging, with the retro beside the merge, or
// its steps then the retro and the merge, where w's task merges, and its steps alone where it does
// not (record.Line).
func (w *Walk) walkLine(besideMerge bool) {
	w.RetroBesideMerge = besideMerge
	w.Line = record.Line(w.Steps, w.Merges, besideMerge)
}

// oneStepOfStep refuses a line that holds the phase step at two places: two steps of roles the
// deployment defines, which both run as step. The table of a line moves by phases (TableOf), and a
// role runs at most one step of a task, so each phase stands at one place of a line of Legion's
// own roles; two steps of step would read as one place, and the pass of the first would start it
// again rather than move the task on. This release walks one step of step in a task, and refuses
// the walk of two rather than run it wrong.
func oneStepOfStep(line []phase.Phase, steps []record.PlanStep) error {
	first := slices.Index(line, phase.Step)
	if first < 0 {
		return nil
	}
	if again := slices.Index(line[first+1:], phase.Step); again >= 0 {
		second := first + 1 + again
		return fmt.Errorf("steps %d (%s) and %d (%s) of task %s both run as step, and this release walks one step of a role the deployment defines in a task",
			first+1, steps[first].Role, second+1, steps[second].Role, steps[first].Task)
	}
	return nil
}

// PlaceOf is where the task stands while its issue stands in p, on the walk's line
// (record.PlaceOn): the retro and the merge only where the line holds them, which the line of a
// task that does not merge does not. The line of the retro beside the merge holds the merge and no
// retro, whose retro is no phase of it but runs, and is recorded, at the task's retro place, so
// the retro's place is the task's there too (RetroBesideMerge).
func (w Walk) PlaceOf(p phase.Phase) (record.TaskPlace, bool) {
	merges := slices.Contains(w.Line, phase.Merging)
	switch {
	case p == phase.Merging && !merges,
		p == phase.Retro && !slices.Contains(w.Line, phase.Retro) && !(w.RetroBesideMerge && merges):
		return record.TaskPlace{}, false
	}
	return record.PlaceOn(w.Line, p)
}

// endingRole is the role whose step a move of w's task out of from ends. For a run with plan rows
// at step it is the role the step at the task's place names, as the plan's running steps read it
// (record.StoredPlan.Running), so a step of the task is never read as another task's step at the
// same phase; everywhere else it is from's own role (RoleFor).
func (w Walk) endingRole(from phase.Phase) claim.Role {
	if w.Stored && from == phase.Step && w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 && w.Place.Position <= len(w.Steps) {
		return claim.Role(w.Steps[w.Place.Position-1].Role)
	}
	return RoleFor(from)
}

// stepAt is the plan step whose agent does the work of place on w, as an issue's running steps read
// it (pods.RunningColumn): for a step, that step, so the steps of one key are one agent; for the
// retro, the task's last step of the type implementation, which runs it. A walk with no plan rows
// holds none, and neither does the merge or a place the task does not hold.
func (w Walk) stepAt(place record.TaskPlace) (record.PlanStep, bool) {
	if !w.Stored {
		return record.PlanStep{}, false
	}
	switch place.Kind {
	case record.PlaceStep:
		if place.Position >= 1 && place.Position <= len(w.Steps) {
			return w.Steps[place.Position-1], true
		}
	case record.PlaceRetro:
		for i := len(w.Steps) - 1; i >= 0; i-- {
			if w.Steps[i].Type == plan.TypeImplementation {
				return w.Steps[i], true
			}
		}
	}
	return record.PlanStep{}, false
}

// steps is the part of the line each step runs: all of it but the retro and the merge
// (record.LineSteps).
func (w Walk) steps() []phase.Phase {
	return record.LineSteps(w.Line)
}

// afterSteps is the phase the pass of the last step of w's task moves its issue into: merging on
// the line of the retro beside the merge, and the retro on every other line.
func (w Walk) afterSteps() phase.Phase {
	if w.RetroBesideMerge {
		return phase.Merging
	}
	return phase.Retro
}

// MovesBack says whether a move of w's task from the phase from to the phase to goes back by the
// task's own order: to stands before from on w's line, its steps in the task's order, then the
// retro, then the merge. Each role runs at most one step of a task, and a task holds one step that
// runs as step (oneStepOfStep), so each phase stands at one place of the line. A phase the line
// does not hold goes back nowhere, and nothing goes back into it. A run with no plan rows walks
// today's line, phase.Order, so this is phase.MovesBack for it.
// A task in another order than today's so counts its move back from testing to reviewing (the
// steps `implementer reviewer tester`), and not the review's approval from reviewing to testing,
// which moves it on.
func (w Walk) MovesBack(from, to phase.Phase) bool {
	return phase.MovesBackOn(w.Line, from, to)
}

// taskStanding is where an issue stands for w's task alone (record.TaskStanding) at the phase its
// place derives (placePhase): the phase and the hold a copy of the issue read for that task
// (record.Issue.ViewTask) starts from, which stands where scopeStanding puts it, keeping the
// issue's own standing in three cases; and the one reading of each task that issuePhaseOfTasks
// ranks. A held task is read by its own state (record.TaskHeld) and its own hold reason
// (Walk.HoldReason), not from the issue's hold.
func taskStanding(w Walk) (phase.Phase, *record.Hold) {
	return record.TaskStanding(w.placePhase(), w.State, w.HoldReason)
}

// placePhase is the phase w's task stands at by its place on w's line (record.PhaseAt): at a step,
// the phase its role runs as (plan.RunsAs, which record.Line reads), step for a role Legion's own
// roles do not hold, as the issue's running steps read that step (record.RunningOf). So a copy of
// an issue read for a task at such a step stands at step, the phase its running step runs as, as
// issuePhaseOfTasks ranks it (orderRank).
func (w Walk) placePhase() phase.Phase {
	return record.PhaseAt(w.Line, w.Place, w.State)
}

// issuePhaseOfTasks is the one function that derives where an issue whose run has plan rows stands
// from tasks, the walk of each of its tasks in task id order (walksOf): issues.phase and the
// issue's hold. In this order:
//
//  1. Each task is done or left: done, with no hold.
//  2. A task runs: the phase of the running task whose phase comes first in today's order
//     (phase.Order), a step of a role the deployment defines at the place of implementing, with
//     no hold. The slot (record.KeepsSlot), the Dispatch status (PhaseStatus) and the issue's work
//     (record.AtWork) each read the issue's phase as one value, and each reads the least finished
//     work: one task implementing and one in review keeps the slot and shows in_progress.
//  3. No task runs, and a task is held or stopped: held, from the phase of the first such task in
//     that order, for its hold's reason, task-stopped for a stopped task (taskStanding).
//  4. Else each task that is not done waits: admitted.
//
// Of two tasks at one phase the first in task id order is taken. For one task it is where that
// task stands (taskStanding). issues.phase so names the phase of no step but one: a reader that
// asks which steps run reads the issue's running steps (record.Issue.Running).
func issuePhaseOfTasks(tasks []Walk) (phase.Phase, *record.Hold) {
	at, hold, _ := standingOfTasks(tasks)
	return at, hold
}

// standingOfTasks is issuePhaseOfTasks with the index in tasks of the task whose standing decides
// it: the running task taken, else the held or stopped task taken, else the first task that waits,
// and the first task where each is done or left; -1 for no task. A refusal of a write that
// disagrees with the tasks names that task (WriteIssue).
func standingOfTasks(tasks []Walk) (phase.Phase, *record.Hold, int) {
	running, holding := -1, -1
	runner, holder, waiter, done := -1, -1, -1, -1
	var runs phase.Phase
	var hold *record.Hold
	for i, w := range tasks {
		at, held := taskStanding(w)
		switch w.State {
		case record.TaskDone, record.TaskLeft:
			if done < 0 {
				done = i
			}
		case record.TaskRunning:
			if rank := orderRank(at); running < 0 || rank < running {
				running, runs, runner = rank, at, i
			}
		case record.TaskHeld, record.TaskStopped:
			if rank := orderRank(held.From); holding < 0 || rank < holding {
				holding, hold, holder = rank, held, i
			}
		default:
			if waiter < 0 {
				waiter = i
			}
		}
	}
	switch {
	case runner >= 0:
		return runs, nil, runner
	case holder >= 0:
		return phase.Held, hold, holder
	case waiter >= 0:
		return phase.Admitted, nil, waiter
	}
	return phase.Done, nil, done
}

// orderRank is where p stands in today's order (phase.Order), from 1, for issuePhaseOfTasks's rule:
// a step of a role the deployment defines at the place of implementing, and 0 for a phase before
// that order, the admitted of a task at no act.
func orderRank(p phase.Phase) int {
	if p == phase.Step {
		p = phase.Implementing
	}
	return slices.Index(phase.Order, p) + 1
}

// moveTask is the one writer of where a task stands: it moves s's task to the place of to in state
// (record.Store.MoveTask), keeping its place on a move to done and standing it at no act on a move
// to admitted, where a task waits for its first step (waitForFirstStep), and sets the phase of s's
// copy to the phase that place derives (record.PhaseAt) and its running steps to the ones a fresh
// read of the copy standing there gives (record.Store.RunningSteps), in the caller's transaction
// and before the caller's write of the issue (putScope, which writes the issue in the phase its
// tasks derive), so a caller that reads the copy after the move reads the steps a fresh read gives:
// the moved task's step at its new place, with the role and the phase of that place, and none for
// a task moved to no act, done or left. The steps are read with no hold, whatever hold the copy
// carries into the move: each caller clears that hold after the move, or sets one from the phase
// the move reached, and a hold from that phase reads the same steps. The one hold that reads them
// otherwise is a parent's for its children from merging, under which the parent stands at its
// retro (record.RunningOf), and the move that sets it reads them again under it (arrive,
// readRunning). s's walk then stands where the
// task does, for whatever the caller reads of it after the move. No move writes a wait of the step
// it moves to: the store's move ends any wait the task had, and the start that follows the move
// (Engine.start) writes the wait of a step whose agent does a step of another task, so the moved
// task's step is a running step until that start. A run with no plan rows has no task to move: its
// copy's phase is to, as it always was, and its one running step stands at to (record.RunningOf). A
// move to where the task already stands writes nothing. s's copy and walk are moved together, so no
// move of a task is written on a bare issue.
func (e *Engine) moveTask(ctx context.Context, tx pgx.Tx, s *TaskScope, to phase.Phase, state record.TaskState) error {
	issue, w := &s.issue, &s.walk
	if !w.Stored {
		issue.Phase = to
		issue.Running = record.RunningOf(unheld(*issue), false, nil)
		return nil
	}
	place := w.Place
	switch to {
	case phase.Done:
		// The task keeps its place.
	case phase.Admitted:
		place = record.TaskPlace{}
	default:
		var ok bool
		if place, ok = w.PlaceOf(to); !ok {
			return fmt.Errorf("move task %s of %s to %s: its line %v holds no such phase", w.Task, issue.Key, to, w.Line)
		}
	}
	if place != w.Place || state != w.State {
		if err := e.store.MoveTask(ctx, tx, issue.Key, issue.Generation, w.Task, place, state); err != nil {
			return err
		}
		w.Place, w.State, w.Wait, w.WaitSince = place, state, record.StepWaitNone, nil
	}
	issue.Phase = record.PhaseAt(w.Line, place, state)
	running, err := e.store.RunningSteps(ctx, tx, unheld(*issue))
	if err != nil {
		return err
	}
	issue.Running = running
	return nil
}

// unheld is issue with no hold, standing in its own phase.
func unheld(issue record.Issue) record.Issue {
	issue.Hold = nil
	return issue
}

// readRunning sets issue.Running to the running steps a fresh read of issue gives as the caller
// holds it, its hold with it (record.Store.RunningSteps), in the caller's transaction and before
// the caller's write of issue. It is the read of a move that holds its task (arrive, for a
// parent's hold before its retro) and of the release of a parent held for its children
// (StartHeldRetro): the task's hold marks its step held (record.RunningStep.Held), and a parent's
// hold for its children from merging stands it at another phase than its task's place derives
// (record.StandsAt, record.PlacedAt), whose step at its merge is read as its retro's while the
// hold stands (record.RunningOf). The move that sets that hold read the steps with no hold
// (moveTask), and its release moves no task, so each reads them here, and the issue in hand
// carries the steps a fresh read of it gives.
func (e *Engine) readRunning(ctx context.Context, tx pgx.Tx, issue *record.Issue) error {
	running, err := e.store.RunningSteps(ctx, tx, *issue)
	if err != nil {
		return err
	}
	issue.Running = running
	return nil
}

// ReleaseHeldTasks writes each held task of issue's run (record.TaskHeld) running again at its
// place, with no hold reason (record.Store.ReleaseTask), in task id order; a run with no plan rows
// holds none. Each write that ends issue's hold with no task of its own and without a move of its
// task makes it, in its transaction and before the write of the issue: the adoption into another
// tree (moveIntoTree) and admission's re-admission at a new generation. The two writes that end the
// hold of one task release that task alone, on its scope (releaseTask): the retry (retryPhase) and
// the start of a retro held for children (StartHeldRetro). A move of the task (moveTask) needs
// none, since a move of a held task ends its hold (record.Store.MoveTask). So a task held with its
// issue, as store migration 20261204000100_task_held holds the running task of each issue held at
// the upgrade, does not stay held once the issue's hold has ended.
func (e *Engine) ReleaseHeldTasks(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.State != record.TaskHeld {
			continue
		}
		if err := e.store.ReleaseTask(ctx, tx, issue.Key, issue.Generation, task.Task); err != nil {
			return err
		}
	}
	return nil
}

// WriteIssue writes issue (record.Store.PutIssue), the issue itself and never a copy read for one
// of its tasks, which a step handler writes through putScope: the aggregate write of the workflow
// and of admission, and no other code of either package calls a store's PutIssue. issues.phase and
// the places of the run's tasks are two records of where the issue stands, and WriteIssue refuses
// a write in which they disagree: a run with plan rows stands where its tasks put it, whatever the
// plan's count of tasks (derivedStanding: issuePhaseOfTasks; a root that waits on a person before
// its first step in awaiting_person over admitted; a parent that waits on its open Dispatch
// children in awaiting_children over the phase of the start it holds of a running task, that
// task's own start where the tasks hold starts of their own (Walk.HeldStart) and else
// record.ChildrenWait.Start;
// and a hold the release before wrote on the issue alone, where a task runs and none is held or
// stopped, heldBeforeOver), a hold from the phase its tasks' hold is from, the phase of the place
// its task stands at (record.PlacedAt). No hold is from
// awaiting_person or awaiting_children, which the issues table refuses (issues_held_from_check,
// issues_children_wait_shape). The refusal names the phase the write stands in (a hold by the
// phase it is from, a wait on children by the start it holds) and the task whose standing decides
// the issue's (standingOfTasks): its state, its place and the phase that place stands in. It reads
// the plan in the caller's transaction, after any move of a task (moveTask), so a write that names
// its phase itself is checked against the store and not against the caller's copy. A run with no
// plan rows has only its phase, and is written as given.
func (e *Engine) WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return err
	}
	if stored != nil {
		at, hold := derivedStanding(issue, walks, heldBeforeOver(walks))
		if issue.Phase != at || at == phase.Held && (issue.Hold == nil || hold == nil || issue.Hold.From != hold.From) {
			return writeRefusal(issue, walks)
		}
	}
	return e.store.PutIssue(ctx, tx, issue)
}

// writeRefusal is WriteIssue's refusal of issue, whose phase disagrees with tasks, the walk of each
// task of its run: the phase issue stands in, held from the phase its hold is from, or waiting on
// its children holding the start of a phase, and the state, the place and the phase of that place
// of the task whose standing decides the issue's (standingOfTasks).
func writeRefusal(issue record.Issue, tasks []Walk) error {
	stands := string(record.PlacedAt(issue))
	switch {
	case issue.Phase == phase.AwaitingChildren && issue.ChildrenWait != nil:
		stands = "awaiting_children, holding the start of " + string(issue.ChildrenWait.Start)
	case record.PlacedAt(issue) != issue.Phase:
		stands = "held from " + stands
	}
	_, _, decides := standingOfTasks(tasks)
	if decides < 0 {
		return fmt.Errorf("put %s at generation %d: it stands in %s, and its plan holds no task", issue.Key, issue.Generation, stands)
	}
	w := tasks[decides]
	return fmt.Errorf("put %s at generation %d: it stands in %s, and its task %s is %s at %+v, which stands in %s",
		issue.Key, issue.Generation, stands, w.Task, w.State, w.Place, record.PhaseAt(w.Line, w.Place, w.State))
}

// row is the row of w's table that moves an issue standing in from on trigger, into target where
// a target is named, whose guard admits snapshot. A failed step of a task with plan rows returns
// its work to the step its plan reads (returnTarget, or the step a completion names), which is
// an earlier step of the task's line but not always implementing, the one target of the table's
// two returns (stepRows). Such a return is the table's row of the failed step's trigger with that
// step as its target (returnRow).
func (w Walk) row(from phase.Phase, trigger TriggerKind, target phase.Phase, snapshot Snapshot) (Row, bool) {
	for _, row := range w.table() {
		if row.From == from && row.Trigger == trigger && (target == "" || row.To == target) && (row.Guard == nil || row.Guard(snapshot)) {
			return row, true
		}
	}
	if w.Stored && returnsWork(trigger) && target != "" {
		return w.returnRow(from, trigger, target, snapshot)
	}
	return Row{}, false
}

// returnsWork says whether trigger is a failed step returning its task's work to an earlier step:
// the tester's fail, a review's request for changes and the fail of a step that runs as step. A
// backward move names its own target, which a backward row of the line serves.
func returnsWork(trigger TriggerKind) bool {
	return trigger == TriggerTesterFailed || trigger == TriggerReviewRejected || trigger == TriggerStepFailed
}

// returnRow is the return of the failed step standing at from to the earlier step of w's task
// that runs as target: the table's row of from on trigger, whose target becomes target and whose
// effects become the effects of a move into target (effectsInto). A target that is not a step of
// the task before from returns nothing.
func (w Walk) returnRow(from phase.Phase, trigger TriggerKind, target phase.Phase, snapshot Snapshot) (Row, bool) {
	at, _ := w.PlaceOf(from)
	to, _ := w.PlaceOf(target)
	if at.Kind != record.PlaceStep || to.Kind != record.PlaceStep || to.Position >= at.Position {
		return Row{}, false
	}
	for _, row := range w.table() {
		if row.From == from && row.Trigger == trigger && (row.Guard == nil || row.Guard(snapshot)) {
			row.To, row.Effects = target, effectsInto(target)
			return row, true
		}
	}
	return Row{}, false
}

// returnTarget is the step the failed step of w's task standing at from returns the work to when
// the completion names none: the first step before it whose recorded type is implementation
// (record.PlanStep.Type), as the phase that step runs as. ok is false where no step before it has
// that type: the task then stops (stopUnreturned). Each failed step a plan of this release can
// hold comes after its implementer (plan.Supported), so only a stored type that no plan gives
// reaches that answer.
func (w Walk) returnTarget(from phase.Phase) (phase.Phase, bool) {
	at, _ := w.PlaceOf(from)
	if at.Kind != record.PlaceStep {
		return "", false
	}
	for i, step := range w.Steps[:at.Position-1] {
		if step.Type == plan.TypeImplementation {
			return w.steps()[i], true
		}
	}
	return "", false
}

// returnOf is the row the failed step of w's task standing where issue stands moves by on trigger
// when its completion names no step to return to (target ""): the return of its work to the step
// its plan reads from the steps' recorded types (returnTarget), or stops, where no step before it
// can take the work and the task stops instead (stopUnreturned). A run with no plan rows, and
// every other move, keeps row, whose target for a failed step is implementing, as today's line's.
func (w Walk) returnOf(issue record.Issue, trigger TriggerKind, target phase.Phase, row Row, snapshot Snapshot) (Row, bool, error) {
	if !w.Stored || !returnsWork(trigger) || target != "" {
		return row, false, nil
	}
	to, found := w.returnTarget(issue.Phase)
	if !found {
		return Row{}, true, nil
	}
	returned, ok := w.row(issue.Phase, trigger, to, snapshot)
	if !ok {
		return Row{}, false, fmt.Errorf("return the work of %s from %s to %s: its line %v holds no such return", issue.Key, issue.Phase, to, w.Line)
	}
	return returned, false, nil
}

// returnStep is the phase of step n of w's task, the step that the report of the failed step
// standing at failed names as the one its task returns to (returnTo), or why that report is
// refused, which changes nothing: an issue with no plan rows has no step to name, a failed phase
// that runs no step of the task's line now names no step to return from, a place past the task's
// last step names no step of it, and the failed step itself or a later one is not earlier (the
// spec's words: a report that names a step of another task, or a step that is not earlier). The
// sentences take the route's shape for a returnTo it refuses before the workflow reads one (api's
// INVALID_RETURN_TO). The failed phase is off the line where a later version of the plan took its
// step away while the report was on its way: the report is of a run the daemon ended without it
// (leftItsPhase), and the route takes returnTo on every tester's fail.
func returnStep(issue record.Issue, w Walk, failed phase.Phase, n int) (phase.Phase, string) {
	if !w.Stored {
		return "", fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send the fail again without returnTo; this report moved nothing",
			n, issue.Key)
	}
	at, _ := w.PlaceOf(failed)
	if at.Kind != record.PlaceStep {
		return "", fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so this fail names no step of the task to return to; send the fail again without returnTo; this report moved nothing",
			n, w.Task, issue.Key, failed, strings.Join(plan.Words(record.NamedSteps(w.Steps)), " "))
	}
	role := w.Steps[at.Position-1].Role
	switch {
	case n > len(w.Steps):
		return "", fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose step %d (%s) failed; send the fail again naming an earlier step of that task, or without returnTo; this report moved nothing",
			n, w.Task, issue.Key, len(w.Steps), at.Position, role)
	case n >= at.Position:
		return "", fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before step %d (%s), the step that failed; send the fail again naming an earlier step, or without returnTo; this report moved nothing",
			n, n, w.Steps[n-1].Role, w.Task, issue.Key, at.Position, role)
	}
	return w.steps()[n-1], ""
}

// table is the table of w's line: Table for a run with no plan rows, which is TableOf(phase.Order)
// built once, and the table of the task's line otherwise.
func (w Walk) table() []Row {
	if !w.Stored {
		return Table
	}
	return TableOf(w.Line)
}
