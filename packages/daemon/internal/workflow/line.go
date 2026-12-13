package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Walk is the line of phases one task of an issue's run walks, and where that task stands on it. A
// run with plan rows (record.Store.Plan at the issue's generation) walks the line of each of its
// tasks' steps (walkLine, on record.Line): each step runs as the phase of its role, step for a role
// the deployment defines, then, where the task is the one that merges (Merges), Legion's own merge,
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
	// reads it, and only the line of the task that merges differs by it (walkLine). It is false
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
	// Roles are the roles the plan in force defines (record.StoredPlan.Roles), which a step of its
	// task may name beside the deployment's; none where the run has no plan rows.
	Roles []record.PlanRole
}

// todaysSteps is the steps of the task default of a run with no plan rows, which walks today's
// line, phase.Order: the default steps of a project that names none (config.Project.RunsByDefault),
// never the configured project's, so such a run walks today's line whatever `default_steps` says,
// and its places, and the ids of its records, stay where the release before put them. Each takes
// the type of its role among Legion's own (record.BuiltinDeployment), whatever the deployment
// defines. They are read once.
var todaysSteps = planSteps(record.BuiltinDeployment.Roles, "", 0, defaultTask, config.Project{}.RunsByDefault())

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
// its own task (walkOfTask).
func readWalks(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (*record.StoredPlan, []Walk, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	return stored, walksOf(issue.Key, stored), nil
}

// walksOf is the walk of each task of stored, the plan of the run of the issue keyed key, in task
// id order (record.StoredPlan.Tasks): today's walk alone for a run with no plan rows (todaysWalk).
// It is what the phase of an issue of several tasks is derived from (issuePhaseOfTasks).
func walksOf(key string, stored *record.StoredPlan) []Walk {
	if stored == nil {
		return []Walk{todaysWalk()}
	}
	merging, _ := stored.MergingTask()
	walks := make([]Walk, len(stored.Tasks))
	for at, task := range stored.Tasks {
		walks[at] = walkOfTask(key, stored, task, merging)
	}
	return walks
}

// walkOfTask is the walk of task, a task of stored, the plan of the issue keyed key, whose task
// that merges is merging (record.StoredPlan.MergingTask), "" for none, on the line its run's record
// says the run walks (record.StoredPlan.RetroBesideMerge, walkLine). Each step runs as the phase
// of its role (plan.RunsAs), so two steps of roles the deployment defines both run as step, at two
// places of the line.
func walkOfTask(key string, stored *record.StoredPlan, task record.PlanTask, merging string) Walk {
	w := Walk{Stored: true, Task: task.Task, Branch: task.BranchOf(key), Text: task.BlockText, Steps: stored.Steps[task.Task], Needs: task.Needs,
		Merges: task.Task == merging, State: task.State, Place: task.Place, StoppedReason: task.StoppedReason,
		HoldReason: task.HoldReason, HeldStart: task.HeldStart, Wait: task.StepWait, WaitSince: task.StepWaitSince,
		Version: stored.Version, Roles: stored.Roles}
	w.walkLine(stored.RetroBesideMerge)
	return w
}

// walkLine puts w, a walk with plan rows, on the line its run's record says the run walks
// (record.RunRetro.RetroBesideMerge): where w's task merges, its steps then merging, with the retro
// beside the merge, or its steps then the retro and the merge (record.Line), and its steps alone
// where it does not merge, on both lines. It is the one place the line of the retro beside the
// merge is built: every reader of a line in record reads it the same as the line it is built from
// (record.PlaceOn, record.PhaseAt through record.LineSteps).
func (w *Walk) walkLine(besideMerge bool) {
	w.RetroBesideMerge = besideMerge
	if w.Merges && besideMerge {
		w.Line = append(record.Line(w.Steps, false), phase.Merging)
		return
	}
	w.Line = record.Line(w.Steps, w.Merges)
}

// PlaceOf is the first place of w's line that runs as p, the place of the first position of the
// line that holds p (record.PlaceOn): the step of the line that runs as p, at its place from 1, or
// the retro or the merge at place 0 only where the line holds them, which the line of a task that
// does not merge does not. A phase the line does not hold has no place. The line of the retro
// beside the merge holds the merge and no retro, whose retro is no phase of it but runs, and is
// recorded, at the task's retro place, so the retro's place is the task's there too
// (RetroBesideMerge). Two steps that run as step are two places, so a reader of where the task
// stands reads placeIn, and PlaceOf serves a phase that stands once in its line.
func (w Walk) PlaceOf(p phase.Phase) (record.TaskPlace, bool) {
	merges := slices.Contains(w.Line, phase.Merging)
	switch {
	case p == phase.Merging && !merges,
		p == phase.Retro && !slices.Contains(w.Line, phase.Retro) && !(w.RetroBesideMerge && merges):
		return record.TaskPlace{}, false
	}
	return record.PlaceOn(w.Line, p)
}

// placeIn is where w's task stands while its issue stands in p: for a stored walk, w.Place where
// the phase it derives for a running task (record.PhaseAt) is p, and no place otherwise; for a
// walk with no plan rows, and for a stored task at no act whose issue already stands in a step
// (plan rows written while the issue stood there, before any move named a place), the place of p
// on the line (PlaceOf), the first that runs as p. moveTask keeps w.Place with the phase of the
// scope's copy, so a caller that reads the walk and the copy in one transaction finds one place.
func (w Walk) placeIn(p phase.Phase) (record.TaskPlace, bool) {
	if !w.Stored || w.Place.Kind == "" {
		return w.PlaceOf(p)
	}
	if record.PhaseAt(w.Line, w.Place, record.TaskRunning) != p {
		return record.TaskPlace{}, false
	}
	return w.Place, true
}

// endingRole is the role whose step a move of w's task out of from ends. For a run with plan rows
// at step it is the role the step at the task's place names, as the plan's running steps read it
// (record.StoredPlan.Running), so a step of the task is never read as another task's step at the
// same phase, nor as the task's other step that runs as step; everywhere else it is from's own role
// (RoleFor).
func (w Walk) endingRole(from phase.Phase) claim.Role {
	if w.Stored && from == phase.Step && w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 && w.Place.Position <= len(w.Steps) {
		return claim.Role(w.Steps[w.Place.Position-1].Role)
	}
	return RoleFor(from)
}

// stepAt is the plan step whose agent does the work of place on w, as an issue's running steps read
// it (pods.RunningColumn): for a step, that step, so the steps of one key are one agent; for the
// retro, the task's last step of the type implementation (implementationPlace), which runs it. A
// walk with no plan rows holds none, and neither does the merge or a place the task does not hold.
func (w Walk) stepAt(place record.TaskPlace) (record.PlanStep, bool) {
	if !w.Stored {
		return record.PlanStep{}, false
	}
	return record.StepOfPlace(w.Steps, place)
}

// implementationPlace is the place of the step whose agent does the implementation work of w's
// task where it stands at place, the one rule of that agent whatever its role is called: the last
// step of the type implementation (record.PlanStep.Type) at or before place, so a step of that type
// is its own, and every step stands before the retro and the merge; where none stands there - a
// task sent back to a step before every step of that type, or a place its line does not hold - the
// task's last step of that type, whose agent made the head the task stands on. That agent runs the
// retro (stepAt), is asked to merge the base forward (mergeForward) and is told what CI said of its
// head (tellChecks), each as the role of its step (implementationAgent). A walk with no plan
// rows names its implementer's step. ok is false for a task with no step of that type.
func (w Walk) implementationPlace(place record.TaskPlace) (record.TaskPlace, bool) {
	reached := len(w.Steps)
	if place.Kind == record.PlaceStep && place.Position >= 1 && place.Position <= len(w.Steps) {
		reached = place.Position
	}
	last := 0
	for i := len(w.Steps) - 1; i >= 0; i-- {
		if w.Steps[i].Type != plan.TypeImplementation {
			continue
		}
		if i < reached {
			return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}, true
		}
		if last == 0 {
			last = i + 1
		}
	}
	if last == 0 {
		return record.TaskPlace{}, false
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: last}, true
}

// atImplementation says whether w's task, while its issue stands in at, stands at the step whose
// agent does its implementation work there (implementationPlace from placeIn, as
// implementationAgent reads it): implementing on today's steps, or a step of the type
// implementation under another role's name, which runs as step. There the work a merge forward
// needs is already where the issue stands (mergeForward), and a move in drops the merge forward
// the record holds (mergeForwardOnEntry). The retro, which that agent also runs (stepAt), is not
// that step: the retro is an assignment of its own.
func (w Walk) atImplementation(at phase.Phase) bool {
	place, _ := w.placeIn(at)
	step, ok := w.implementationPlace(place)
	return ok && step == place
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

// MovesBack says whether row moves w's task back by the task's own order: whether the row's
// ToPlace ranks below its FromPlace (record.TaskPlace.Rank), an earlier step by its place, every
// step before the retro, the retro before the merge. So a move from step 3 back to step 2 goes back
// though both run as step, and a task in another order than today's counts its move back from
// testing to reviewing (the steps `implementer reviewer tester`), and not the review's approval
// from reviewing to testing, which moves it on. A walk with no plan rows walks today's line,
// phase.Order, whose places rank its phases in that order, so its answer for each row of its
// table is phase.MovesBack's of the row's two phases.
func (w Walk) MovesBack(row Row) bool {
	return row.ToPlace.Kind != "" && row.ToPlace.Rank() < row.FromPlace.Rank()
}

// taskStanding is where an issue stands for w's task alone (record.TaskStanding) at the phase its
// place derives (placePhase): the phase and the hold a copy of the issue read for that task
// (record.Issue.ViewTask) starts from, which stands where scopeStanding puts it, keeping the
// issue's own standing in the cases record.StandingOfTask lists; and the one reading of each task
// that issuePhaseOfTasks ranks. A held task is read by its own state (record.TaskHeld) and its own
// hold reason (Walk.HoldReason), not from the issue's hold.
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

// implementationStart is the place of the first step of w's task of the type implementation
// (record.PlanStep.Type), from which a merge forward stands (classify.MergeForwardStands): the
// implementer's step on today's steps and for a walk with no plan rows, or a step of that type
// under another role's name; no place for a task with none.
func (w Walk) implementationStart() record.TaskPlace {
	for i, step := range w.Steps {
		if step.Type == plan.TypeImplementation {
			return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
		}
	}
	return record.TaskPlace{}
}

// implements says whether role runs a step of w's task of the type implementation: a role whose
// agent implementationPlace can name, the agent a merge forward before merging is asked of
// (implementationAgent). An ask of a role that runs none is withdrawn (withdrawStaleAsk).
func (w Walk) implements(role claim.Role) bool {
	return slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool {
		return step.Type == plan.TypeImplementation && claim.Role(step.Role) == role
	})
}

// mergeForwardStands says whether a merge forward stands for w's task at place
// (classify.MergeForwardStands): at its first implementation step (implementationStart) or a place
// after it. A move back before that step leaves no merge forward standing, even if the task
// started the step before the move.
func mergeForwardStands(w Walk, place record.TaskPlace) bool {
	return classify.MergeForwardStands(w.implementationStart(), place)
}

// moveTask is the one writer of where a task stands: it moves s's task to place in state
// (record.Store.MoveTask), the place the caller names for the move into to, and refuses, writing
// nothing, a place and state that do not derive to (record.PhaseAt). It sets the phase of s's copy
// to to and its running steps to the ones a fresh read of the copy standing there gives
// (record.Store.RunningSteps), in the caller's transaction and before the caller's write of the
// issue (putScope, which writes the issue in the phase its tasks derive), so a caller that reads
// the copy after the move reads the steps a fresh read gives: the moved task's step at its new
// place, with the role and the phase of that place, and none for a task moved to no act, done or
// left. The steps are read with no hold, whatever hold the copy carries into the move: each caller
// clears that hold after the move, or sets one, and a hold reads other steps than this read gives
// (record.RunningOf): a task's hold marks its step held (record.RunningStep.Held), and a parent's
// hold for its children from merging reads its step at its retro. So the move that holds its task
// reads them again under the hold it sets (arrive, readRunning). s's walk then stands where
// the task does, for whatever the caller reads of it after the move.
//
// A move to verifying is refused as a move to done is: its place and state must derive done
// (record.PhaseAt, which derives no verifying), the task done or left there, and the copy then
// stands in verifying over that done. Two moves reach verifying, each at the place a move to done
// of its kind names. The merge's (closeMerged, enterVerifying) moves the task that merges, done at
// its merge, the row's own place (Row.ToPlace): the task's work merged, and what the issue waits
// for is its close. The end of a next change with no pull request (endChange) moves every task of
// the change's run where it stands (Walk.Place), as a leave does, in the state leaveState gives:
// done, except that a task already left stays left. The issue's write keeps verifying over the
// done its tasks derive (derivedStanding).
//
// No move writes a wait of the step it moves to: the store's move ends any wait the task had, and
// the start that follows the move (Engine.start) writes the wait of a step whose agent does a step
// of another task, so the moved task's step is a running step until that start. A run with no plan
// rows has no task to move: its copy's phase is to, as it always was, and its one running step
// stands at to (record.RunningOf). A move to where the task already stands writes nothing. s's copy
// and walk are moved together, so no move of a task is written on a bare issue.
func (e *Engine) moveTask(ctx context.Context, tx pgx.Tx, s *TaskScope, to phase.Phase, place record.TaskPlace, state record.TaskState) error {
	issue, w := &s.issue, &s.walk
	if !w.Stored {
		issue.Phase = to
		issue.Running = record.RunningOf(unheld(*issue), false, nil)
		return nil
	}
	derives := to
	if to == phase.Verifying {
		derives = phase.Done
	}
	if derived := record.PhaseAt(w.Line, place, state); derived != derives {
		return fmt.Errorf("move task %s of %s to %s at %+v: that place of its line %v runs as %q", w.Task, issue.Key, to, place, w.Line, derived)
	}
	if place != w.Place || state != w.State {
		if err := e.store.MoveTask(ctx, tx, issue.Key, issue.Generation, w.Task, place, state); err != nil {
			return err
		}
		w.Place, w.State, w.Wait, w.WaitSince = place, state, record.StepWaitNone, nil
	}
	issue.Phase = to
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

// WriteIssue writes issue (putIssue), the issue itself and never a copy read for one of its tasks,
// which a step handler writes through putScope: the aggregate write of the workflow and of
// admission, and no code of either package but putIssue calls a store's PutIssue. issues.phase and
// the places of the run's tasks are two records of where the issue stands, and WriteIssue refuses
// a write in which they disagree: a run with plan rows stands where its tasks put it, whatever the
// plan's count of tasks (derivedStanding: issuePhaseOfTasks; a root that waits on a person before
// its first step in awaiting_person over admitted; a parent that waits on its open Dispatch
// children in awaiting_children over the phase of the start it holds of a running task, that
// task's own start where the tasks hold starts of their own (Walk.HeldStart) and else
// record.ChildrenWait.Start; an issue whose task that merges is done at its merge in verifying,
// waiting for its close, over the done its tasks derive; and a hold the release before wrote on
// the issue alone, where a task runs and none is held or stopped, heldBeforeOver), a hold from the
// phase its tasks' hold is from, the phase of the place its task stands at (record.PlacedAt). No
// hold is from
// awaiting_person or awaiting_children, which the issues table refuses (issues_held_from_check,
// issues_children_wait_shape). The refusal names the phase the write stands in (a hold by the
// phase it is from, a wait on children by the start it holds) and the task whose standing decides
// the issue's (standingOfTasks): its state, its place and the phase that place stands in. It reads
// the plan in the caller's transaction, after any move of a task (moveTask), so a write that names
// its phase itself is checked against the store and not against the caller's copy. A run with no
// plan rows has only its phase, and is written as given. It writes the issue's row through
// putIssue, on the task whose standing decides the issue's (enteredWalk).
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
	task, w := enteredWalk(stored, walks)
	return e.putIssue(ctx, tx, issue, task, w)
}

// putIssue is the one write of an issue's row (record.Store.PutIssue) of WriteIssue and putStanding:
// it reads the issue as the record holds it just before the write and, where the write changes the
// issue's phase, logs the conflict state at it once the fact commits (logPhaseEntry), on task, the
// task entered as its pull request names it, and w, that task's walk. Each writer of the row goes
// through it, so none writes the row without the read the log compares against and the log itself.
func (e *Engine) putIssue(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, w Walk) error {
	prior, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if err := e.store.PutIssue(ctx, tx, issue); err != nil {
		return err
	}
	return e.logPhaseEntry(ctx, tx, prior, issue, task, w)
}

// enteredWalk is the task, as its pull request names it (record.PullRequest.Task), and the walk
// that a write of the issue itself (WriteIssue) names in its PhaseEntryConflictLine, of walks, the
// walk of each task of stored: the task whose standing decides the issue's (standingOfTasks), and
// none where the plan holds no task. A run with no plan rows is task "" on today's walk, the one
// walksOf gives it.
func enteredWalk(stored *record.StoredPlan, walks []Walk) (string, Walk) {
	if stored == nil {
		return "", walks[0]
	}
	if len(walks) == 0 {
		return "", Walk{}
	}
	_, _, decides := standingOfTasks(walks)
	w := walks[decides]
	return w.Task, w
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
// a target is named (the zero place names none), whose guard admits snapshot: the row out of the
// place w's task stands at in from (Row.FromPlace, Walk.placeIn) and into target (Row.ToPlace),
// so two steps that run as one phase take their own rows. A walk with no plan rows walks today's
// line, where each phase stands at one place, so its rows are today's by their phases alone. A
// stored walk's table holds a return from each step to each step before it (StoredTableOf), so a
// failed step returns its work to the step its plan reads (returnTarget, or the step a completion
// names), which is an earlier step of the task's line but not always implementing. An issue in
// verifying runs no step, so placeIn names no place of it; it waits on the merge of its task that
// merges, the place the table keys verifying's one row by (TableOf), and is read there, whatever
// place that task stays at, done: the end of a next change with no pull request leaves it where it
// stood (endChange).
func (w Walk) row(from phase.Phase, trigger TriggerKind, target record.TaskPlace, snapshot Snapshot) (Row, bool) {
	named := target != (record.TaskPlace{})
	at, _ := w.placeIn(from)
	if from == phase.Verifying {
		at, _ = w.PlaceOf(phase.Merging)
	}
	for _, row := range w.table() {
		if row.From != from || row.Trigger != trigger || (row.Guard != nil && !row.Guard(snapshot)) {
			continue
		}
		if row.FromPlace != at || named && row.ToPlace != target {
			continue
		}
		return row, true
	}
	return Row{}, false
}

// returnsWork says whether trigger is a failed step returning its task's work to an earlier step:
// the tester's fail, a review's request for changes and the fail of a step that runs as step. A
// backward move names its own target, which a backward row of the line serves.
func returnsWork(trigger TriggerKind) bool {
	return trigger == TriggerTesterFailed || trigger == TriggerReviewRejected || trigger == TriggerStepFailed
}

// failsIn says whether trigger is the return of a step that runs as p (stepRows): the one fail a
// worker of p reports.
func failsIn(p phase.Phase, trigger TriggerKind) bool {
	for _, step := range stepRows {
		if step.from == p && step.trigger == trigger && step.to != "" {
			return true
		}
	}
	return false
}

// returnTarget is the place the failed step of w's task standing at at returns the work to when
// the completion names none: the first step before it whose recorded type is implementation
// (record.PlanStep.Type), as that step's place. ok is false where no step before it has that type:
// the task then stops (stopUnreturned). A step of a role the deployment defines may stand before
// its task's implementer, and a stored type that no plan gives may stand anywhere; each reaches
// that answer.
func (w Walk) returnTarget(at record.TaskPlace) (record.TaskPlace, bool) {
	if at.Kind != record.PlaceStep || at.Position < 1 || at.Position > len(w.Steps) {
		return record.TaskPlace{}, false
	}
	for i, step := range w.Steps[:at.Position-1] {
		if step.Type == plan.TypeImplementation {
			return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}, true
		}
	}
	return record.TaskPlace{}, false
}

// returnsUnnamed says whether trigger is the fail of the step of w's stored task that issue stands
// in, whose report names no step to return to (target the zero place): its work returns to the
// step its plan reads from the steps' recorded types (returnOf). A step with no step before it has
// no row of its fail in the table at all, and its task stops the same way.
func (w Walk) returnsUnnamed(issue record.Issue, trigger TriggerKind, target record.TaskPlace) bool {
	return w.Stored && returnsWork(trigger) && target == (record.TaskPlace{}) && failsIn(issue.Phase, trigger)
}

// returnOf is the row the failed step of w's task standing where issue stands moves by on trigger
// when its completion names no step to return to (returnsUnnamed): the return of its work to the
// step its plan reads from the steps' recorded types (returnTarget), at that step's place, or
// stops, where no step before it can take the work and the task stops instead (stopUnreturned).
// A task that stands at no place of the issue's phase (Walk.placeIn), and a line that holds no row
// of the return, are errors: the first would otherwise stop the task as though no step before it
// could take the work. A run with no plan rows, and every other move, keeps row, whose target for
// a failed step is implementing, as today's line's.
func (w Walk) returnOf(issue record.Issue, trigger TriggerKind, target record.TaskPlace, row Row, snapshot Snapshot) (Row, bool, error) {
	if !w.returnsUnnamed(issue, trigger, target) {
		return row, false, nil
	}
	at, placed := w.placeIn(issue.Phase)
	if !placed {
		return Row{}, false, fmt.Errorf("return the work of %s from %s, where task %s stands at %+v: its line %v holds no such return", issue.Key, issue.Phase, w.Task, w.Place, w.Line)
	}
	to, found := w.returnTarget(at)
	if !found {
		return Row{}, true, nil
	}
	returned, ok := w.row(issue.Phase, trigger, to, snapshot)
	if !ok {
		return Row{}, false, fmt.Errorf("return the work of %s from %+v to %+v: its line %v holds no such return", issue.Key, at, to, w.Line)
	}
	return returned, false, nil
}

// returnAct is what names a step to go back to: a failed step's report (failReport) or a move back
// (backwardMove). This is the act as a refusal names it, Again what the caller sends again, Verb
// what the step at its place did, and Left what the refusal says the act changed. A fail's
// refusal is kept under its report's key (intake.ApplyFact, returnToOf), so it says the report
// moved nothing rather than that nothing was recorded.
type returnAct struct{ This, Again, Verb, Left string }

var (
	failReport   = returnAct{This: "this fail", Again: "the fail", Verb: "failed", Left: "this report moved nothing"}
	backwardMove = returnAct{This: "this move", Again: "the move", Verb: "moves back", Left: "nothing was recorded"}
)

// returnStep is the one judge of a named place: the place of step n of w's task, which the report
// or the move sent from the place at from names as the one its task returns to (returnTo), or why
// it is refused, which changes nothing. That place is a step of the task, or its retro or its
// merge, from which a move back is sent: every step ranks below the retro and the merge
// (record.TaskPlace.Rank), so each step of the task is earlier than either. An issue with no plan
// rows has no step to name, a place that is no step of the task's line now, nor its retro or its
// merge, names no place to return from, a place past the task's last step names no step of it, and
// the step at from itself or a later one is not earlier (the spec's words: a report that names a
// step of another task, or a step that is not earlier). The sentences take the route's shape for a
// returnTo it refuses before the workflow reads one (api's INVALID_RETURN_TO). from is off the line
// where a later version of the plan took its step away while the report was on its way: the report
// is of a run the daemon ended without it (leftItsPhase), and the route takes returnTo on every
// fail of a step's worker.
func returnStep(issue record.Issue, w Walk, from stepSite, n int, act returnAct) (record.TaskPlace, string) {
	if !w.Stored {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send %s again without returnTo; %s",
			n, issue.Key, act.Again, act.Left)
	}
	at, ok := w.resolveSite(from)
	step := at.Kind == record.PlaceStep && at.Position >= 1 && at.Position <= len(w.Steps)
	if !ok || !step && at.Kind != record.PlaceRetro && at.Kind != record.PlaceMerge {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so %s names no step of the task to return to; send %s again without returnTo; %s",
			n, w.Task, issue.Key, from.at, strings.Join(plan.Words(record.NamedSteps(w.Steps)), " "), act.This, act.Again, act.Left)
	}
	// The place the act is sent from, as the refusals name it: the step with its role, or the retro
	// or the merge.
	sent := at.Kind
	if step {
		sent = fmt.Sprintf("step %d (%s)", at.Position, w.Steps[at.Position-1].Role)
	}
	named := record.TaskPlace{Kind: record.PlaceStep, Position: n}
	switch {
	case n > len(w.Steps):
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s %s; send %s again naming an earlier step of that task, or without returnTo; %s",
			n, w.Task, issue.Key, len(w.Steps), sent, act.Verb, act.Again, act.Left)
	case named.Rank() >= at.Rank():
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that %s; send %s again naming an earlier step, or without returnTo; %s",
			n, n, w.Steps[n-1].Role, w.Task, issue.Key, sent, act.Verb, act.Again, act.Left)
	}
	return named, ""
}

// table is the table of w's line: Table for a run with no plan rows, which is TableOf(phase.Order)
// built once, and the table of the task's line with its places otherwise (StoredTableOf).
func (w Walk) table() []Row {
	if !w.Stored {
		return Table
	}
	return StoredTableOf(w.Line)
}

// reviewFails says whether the step at w.Place, whose fail is the move, counts a review round
// toward review_round_cap: a step of the type review whose agent is not the owner, since the
// owner's own step reviews nothing another agent wrote.
func (w Walk) reviewFails() bool {
	step, ok := record.StepAt(w.Steps, w.Place)
	return w.Stored && ok && step.Type == plan.TypeReview && step.AgentKey != "owner"
}

// placeOfRole is the place of the step of w's task whose role is role, ok false where none is: a
// role runs at most one step of a task.
func (w Walk) placeOfRole(role claim.Role) (record.TaskPlace, bool) {
	for i, step := range w.Steps {
		if claim.Role(step.Role) == role {
			return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}, true
		}
	}
	return record.TaskPlace{}, false
}

// backwardPlace is the place a move back of w's task, whose issue stands in from, to the phase to
// reaches, ok false where none serves it: the one place of w's line that runs as to and ranks
// below where the task stands in from (Walk.placeIn, record.TaskPlace.Rank). A walk with no plan
// rows walks today's line, where each phase stands once, so that is the place of to where to
// stands before from. A stored walk counts the places before the one its task stands at, or,
// for a task at no act whose issue already stands in a step, before the first place of from.
// Where the task stands at no place of from, as for an issue held or done, no place serves the
// move, and none does where no earlier place runs as to, or more than one does (two steps that run
// as step). Where to is step and more than one earlier place runs as step, its third answer is the
// two of them nearest where the task stands, the lower first, which the move's refusal names; it
// is nil in every other case.
func (w Walk) backwardPlace(from, to phase.Phase) (record.TaskPlace, bool, []record.TaskPlace) {
	at, standing := w.placeIn(from)
	if !standing {
		return record.TaskPlace{}, false, nil
	}
	var found []record.TaskPlace
	for i, p := range w.Line {
		if place := placeAt(w.Line, i); p == to && place.Rank() < at.Rank() {
			found = append(found, place)
		}
	}
	switch {
	case len(found) == 1:
		return found[0], true, nil
	case len(found) >= 2 && to == phase.Step:
		return record.TaskPlace{}, false, found[len(found)-2:]
	}
	return record.TaskPlace{}, false, nil
}

// lostAt says whether place is a step of w's task that d lost (lostWork): a step no role may start,
// answering place where it is.
func (w Walk) lostAt(place record.TaskPlace, d plan.Deployment) (record.TaskPlace, bool) {
	if _, _, lost := w.lostWork(place, d); !lost {
		return record.TaskPlace{}, false
	}
	return place, true
}

// lostWork says whether the step of w's task at place is lost to d, and why, in the words the
// task's stop gives (lostStop), with the role the stop's notice names: a step whose role nobody
// defines for the issue (lostRole over d and the roles the plan in force defines,
// Walk.deployment), a role the deployment lost, whose step no role may start (stopLostRole); or a
// step whose role the plan in force defines (plan.RoleOf) with a model d does not list
// (plan.Deployment.Lists), a model the deployment no longer lists. Legion's own roles are in every
// deployment (config.Config.Deployment, and New's default), and a role of the plan is kept with
// the version that defines it, so only a role of a deployment's own can be lost. register_plan
// judged a plan role's model against the models listed then, and the role, carried into each
// later generation (record.Store.CarryPlan), keeps it while the settings change under it.
func (w Walk) lostWork(place record.TaskPlace, d plan.Deployment) (why, role string, lost bool) {
	step, ok := record.StepAt(w.Steps, place)
	if !w.Stored || !ok {
		return "", "", false
	}
	planned := w.planRole(step.Role)
	if planned == nil && lostRole(claim.Role(step.Role), d) {
		return fmt.Sprintf("step %d names the role %s, which the deployment no longer defines", place.Position, step.Role), step.Role, true
	}
	if def, source := plan.RoleOf(step.Role, planned, d); source == plan.SourcePlan && !d.Lists(def.Model) {
		return fmt.Sprintf("step %d names the role %s, whose model %s the deployment no longer lists; %s",
			place.Position, step.Role, def.Model, d.Listed()), step.Role, true
	}
	return "", "", false
}

// planRole is the role the plan in force of w's issue defines named name (Roles), as plan.RoleOf
// reads it, and nil where it defines none of that name.
func (w Walk) planRole(name string) *plan.PlanRole {
	i := slices.IndexFunc(w.Roles, func(role record.PlanRole) bool { return role.Role == name })
	if i < 0 {
		return nil
	}
	defined := w.Roles[i].PlanRole()
	return &defined
}

// deployment is d as w's issue reads it: the roles d defines and each role the plan in force of
// the issue defines (planDeployment), so a step of a role of the plan is no step of a role the
// deployment lost, and a message to its role reaches it (lostRole).
func (w Walk) deployment(d plan.Deployment) plan.Deployment {
	return planDeployment(record.PlanRoles(w.Roles), d)
}

// planDeployment is d with each role of roles, the roles a plan in force defines, as a role a step
// can name (plan.RolesOf, which reads a role of the plan before the deployment's of its name).
func planDeployment(roles []plan.PlanRole, d plan.Deployment) plan.Deployment {
	if len(roles) == 0 {
		return d
	}
	d.Roles = plan.RolesOf(plan.Plan{Roles: roles}, d)
	return d
}

// lostStep is the first step w's task still has to run whose role d lost (lostAt): the step it
// stands at and each after it, or every step of a task at no act; none for a task at its retro or
// its merge, done, left or stopped. A held task (record.TaskHeld) still has the step it stands at
// to run: a failed claim or its escalation holds it there, and a retry or a person's todo starts
// that step again (retryPhase).
func (w Walk) lostStep(d plan.Deployment) (record.TaskPlace, bool) {
	if !w.Stored || !w.State.RunningOrHeld() && w.State != record.TaskWaiting {
		return record.TaskPlace{}, false
	}
	first := 1
	switch w.Place.Kind {
	case record.PlaceStep:
		first = w.Place.Position
	case record.PlaceRetro, record.PlaceMerge:
		return record.TaskPlace{}, false
	}
	return w.lostFrom(first, d)
}

// lostFrom is the first step of w's task from step first on whose role d lost (lostAt).
func (w Walk) lostFrom(first int, d plan.Deployment) (record.TaskPlace, bool) {
	for n := first; n <= len(w.Steps); n++ {
		if lost, ok := w.lostAt(record.TaskPlace{Kind: record.PlaceStep, Position: n}, d); ok {
			return lost, true
		}
	}
	return record.TaskPlace{}, false
}
