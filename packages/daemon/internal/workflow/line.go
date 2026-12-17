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
// line, phase.Order, as the steps of the task default (record.TodaysSteps), with Stored false, and
// its table is Table, row for row. A behaviour that differs from today reads Stored and
// RetroBesideMerge, and a line with no retro and no merge reads Merges too; the steps of every
// line are read the same way (placeOnWalk).
//
// Line and Steps are read only: an unstored walk's Line is phase.Order itself, and its Steps are
// record.TodaysSteps itself.
type Walk struct {
	// Stored says whether the run has plan rows.
	Stored bool
	// Task is the id of the task: a task of the plan, or defaultTask where the run has none,
	// which is the task its steps are recorded under (StepID).
	Task string
	// ID is the task's stored identity (record.PlanTask.ID), which the issue's wait on its open
	// children names its owner by (record.Issue.WaitHolds); the zero identity where the run has no
	// plan rows, whose task no wait names.
	ID record.TaskID
	// Branch is the GitHub branch the task works on (record.PlanTask.BranchOf), whose working copy
	// each start of the task names (taskWorkingCopy); "" where the run has no plan rows, which
	// works on the issue's own branch.
	Branch string
	// Text is the text of the task's block (record.PlanTask.BlockText), which a step's worker is
	// told (standingPart); "" where the run has no plan rows.
	Text string
	// Steps are the task's steps, by place from 1: record.TodaysSteps where the run has no plan rows.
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
	// HoldOriginUnknown says that the hold of a held or stopped task at no act came from no phase the
	// record knows (record.PlanTask.HoldOriginUnknown), so the task stands held from no phase
	// (taskStanding). A new reason of the hold and a stop keep it (holdTask, stopTask); the end of
	// the hold ends it on the walk as on the row (releaseTask, moveTask, closeMerged), and so does a
	// walk that stands the task at another place (retroWalk). False where the run has no plan rows.
	HoldOriginUnknown bool
	// Wait and WaitSince are what the step at the task's place waits for before its start is
	// delivered, and since when (record.PlanTask.StepWait, StepWaitSince): none for a step whose
	// start was delivered, the join of the task's needs for the step of a task that starts
	// (Engine.moveTask, Engine.start), and its agent for a step whose agent does a step of another
	// task (Engine.start, waitForAgent). A step that waits stands in no step (standingStep): nothing
	// of it started. None where the run has no plan rows.
	Wait      record.StepWait
	WaitSince *time.Time
	// JoinAttempt is the attempt of the join the step waits for, or last waited for
	// (record.PlanTask.JoinAttempt): the task_branch row of that join names it.
	JoinAttempt int
	// Version is the version of the plan in force (record.StoredPlan.Version): where the plan came
	// from, its document and its number, which the run's plan node names (planNode); zero where
	// the run has no plan rows.
	Version record.PlanVersion
	// TaskAttestations is the immutable mode selected by the run's first start.
	TaskAttestations bool
	// Roles are the roles the plan in force defines (record.StoredPlan.Roles), which a step of its
	// task may name beside the deployment's; none where the run has no plan rows.
	Roles []record.PlanRole
}

// todaysWalk is the walk of a run with no plan rows: the task default walking today's steps
// (record.TodaysSteps, the five serial steps of a project that names none, the tester before the
// reviewer, never the configured project's) on today's line, phase.Order, which merges, with
// Stored false.
func todaysWalk() Walk {
	return Walk{Task: defaultTask, Steps: record.TodaysSteps, Line: phase.Order, Merges: true}
}

// LineOf is the line of phases of task, a task of issue's run (Walk.Line, scopeOn), as store holds
// it in tx, and today's line for a run with no plan rows. It is the one order a reader outside the
// engine names a task's steps in, such as the news of an approved design, whose answer for the
// agent of a task's acceptance names the phases a move back reaches (acceptingAnswer): the task is
// named, since the issue's phase names the least finished task of a plan of several. A task the
// plan does not hold is an error.
func LineOf(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, task string) ([]phase.Phase, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return todaysWalk().Line, err
	}
	s, ok := scopeOn(issue, stored, task)
	if !ok {
		return nil, fmt.Errorf("the line of task %q of %s at generation %d: its plan holds no such task", task, issue.Key, issue.Generation)
	}
	return s.walk.Line, nil
}

// readWalks is the walk of each task of issue's run as store holds it in tx (walksOf, over
// record.Store.Plan at the issue's generation): today's walk alone for a run with no plan rows.
// WriteIssue reads it; a scope reads the walk of its own task (walkOfTask).
func readWalks(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) ([]Walk, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return walksOf(issue.Key, stored), nil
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
	w := Walk{Stored: true, Task: task.Task, ID: task.ID, Branch: task.BranchOf(key), Text: task.BlockText, Steps: stored.Steps[task.Task], Needs: task.Needs,
		Merges: task.Task == merging, State: task.State, Place: task.Place, StoppedReason: task.StoppedReason,
		HoldReason: task.HoldReason, HoldOriginUnknown: task.HoldOriginUnknown, Wait: task.StepWait, WaitSince: task.StepWaitSince,
		JoinAttempt: task.JoinAttempt, Version: stored.Version, TaskAttestations: stored.TaskAttestations, Roles: stored.Roles}
	w.walkLine(stored.RetroBesideMerge)
	return w
}

// walkLine puts w on the line its run records: where its task merges, its steps then merging,
// with the retro beside it, or its steps then the retro and merge; otherwise its steps alone.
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

// placeIn is where w's task stands while it stands in p: for a stored walk, w.Place where the
// phase it derives for a running task (record.PhaseAt) is p, and no place otherwise; for a walk
// with no plan rows, and for a stored task at no act whose issue already stands in a step (plan
// rows written while the issue stood there, before any move named a place), the place of p on the
// line (PlaceOf), the first that runs as p. Its callers hand it the phase the task's scope stands
// at (TaskScope.at, standsAt, placedAt), so the place and the phase are read from one walk.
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
// same phase, nor as the task's other step that runs as step; everywhere else it is the role that
// works the first place of w's line that runs as from (record.PlaceRole over w's step there,
// PlaceOf), which on a walk with no plan rows is today's step there (record.TodaysSteps): the
// architect at admitted, which no step runs, and none where w's line holds no place of from.
func (w Walk) endingRole(from phase.Phase) claim.Role {
	if w.Stored && from == phase.Step && w.Place.Kind == record.PlaceStep && w.Place.Position >= 1 && w.Place.Position <= len(w.Steps) {
		return claim.Role(w.Steps[w.Place.Position-1].Role)
	}
	if from == phase.Admitted {
		return claim.RoleArchitect
	}
	place, ok := w.PlaceOf(from)
	if !ok {
		return ""
	}
	return record.PlaceRoleAt(w.Steps, place)
}

// storedTask is the stored task name a role-place lookup takes, empty for today's unstored walk.
func (w Walk) storedTask() string {
	if w.Stored {
		return w.Task
	}
	return ""
}

// runPlace is the place of role's run on w. A role of a join reads its own joined step, not an
// earlier step of the same role; other roles use the ordinary nearest-place rule.
func (w Walk) runPlace(role claim.Role) (record.StepPlace, bool) {
	if at := w.joinedPlace(role); at > 0 {
		return (record.TaskPlace{Kind: record.PlaceStep, Position: at}).StepPlace(w.Task), true
	}
	return record.RunPlaceAt(role, w.storedTask(), w.Place, w.Steps, w.Merges, w.placePhase())
}

// planTask is w's task as its plan row holds it where it stands: its stored identity, id, state,
// place, hold reason and whether its hold's origin is unknown, as the caller's moves left them on w
// (moveTask, holdTask, releaseTask), which is what record.StandingOfTask reads.
func (w Walk) planTask() record.PlanTask {
	return record.PlanTask{ID: w.ID, Task: w.Task, State: w.State, Place: w.Place, HoldReason: w.HoldReason, HoldOriginUnknown: w.HoldOriginUnknown}
}

// stepRole is the role of the step at place, from 1, of w's task, by endingRole's rule read for any
// step of the task rather than the one it stands at: at step the role the deployment defines and
// the plan names, and every other step its phase's own role (RoleFor), so the owner's acceptance,
// whose plan role is `acceptance`, is the architect's. endingRole reads the walk's own place, so
// this asks it on a copy of w standing at place.
func (w Walk) stepRole(place int) claim.Role {
	at := w
	at.Place = record.TaskPlace{Kind: record.PlaceStep, Position: place}
	return at.endingRole(w.steps()[place-1])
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
// place derives (placePhase): the phase and the hold the scope of that task starts from
// (TaskScope.standing, record.StandingOfTask, which keeps the issue's own states over it); and the
// one reading of each task that issuePhaseOfTasks ranks. A held task is read by its own state
// (record.TaskHeld), its own hold reason (Walk.HoldReason) and whether its hold's origin is unknown
// (Walk.HoldOriginUnknown), not from the issue's hold.
func taskStanding(w Walk) (phase.Phase, *record.Hold) {
	return record.TaskStanding(w.placePhase(), w.State, w.HoldReason, w.HoldOriginUnknown)
}

// placePhase is the phase w's task stands at by its place on w's line (record.PhaseAt): at a step,
// the phase its role runs as (plan.RunsAs, which record.Line reads), step for a role Legion's own
// roles do not hold, as the issue's running steps read that step (record.RunningOf). So the scope
// of a task at such a step stands at step, the phase its running step runs as, as
// issuePhaseOfTasks ranks it (orderRank).
func (w Walk) placePhase() phase.Phase {
	return record.PhaseAt(w.Line, w.Place, w.State)
}

// workPhase is the phase the worker of w's task works where the task stands: for a run with plan
// rows, and for a walk a caller placed (retroWalk), the phase of its place (placePhase), whatever
// wait or hold the issue's own states lay over the task, so a start of its step is stamped with
// that phase and its task names it; for a run with no plan rows, whose walk holds no place, the
// phase issue names, the copy the one writer keeps (putStanding), which for such a run is where its
// own states put it (derivedStanding).
func (w Walk) workPhase(issue record.Issue) phase.Phase {
	if w.Stored || w.Place.Kind != "" {
		return w.placePhase()
	}
	return issue.Phase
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
//     that order, for its hold's reason, task-stopped for a stopped task (taskStanding). A hold
//     whose origin is unknown (Walk.HoldOriginUnknown) names no phase and ranks first, as the
//     admitted of a task at no act does (orderRank), so the issue stands held from no phase.
//  4. Else each task that is not done waits: admitted.
//
// Of two tasks at one phase the first in task id order is taken. For one task it is where that
// task stands (taskStanding). issues.phase so names the phase of no step but one: a reader that
// asks which steps run reads the issue's running steps (record.Issue.Running).
func issuePhaseOfTasks(tasks []Walk) (phase.Phase, *record.Hold) {
	at, hold, _ := tasksPhaseBesides(tasks, -1)
	return at, hold
}

// tasksPhaseBesides is issuePhaseOfTasks over tasks with the task at index besides left out, -1
// for none, and whether a task it reads runs: the rule derivedStanding reads where the issue's wait
// on its open children holds the start of that task, its owner, so the other tasks' work puts the
// issue where it stands while one of them runs.
func tasksPhaseBesides(tasks []Walk, besides int) (phase.Phase, *record.Hold, bool) {
	running, holding := -1, -1
	waits := false
	var runs phase.Phase
	var hold *record.Hold
	for i, w := range tasks {
		if i == besides {
			continue
		}
		at, held := taskStanding(w)
		switch w.State {
		case record.TaskPassed, record.TaskDone, record.TaskLeft:
			// These tasks run no step and wait on no prerequisite.
		case record.TaskRunning:
			if rank := orderRank(at); running < 0 || rank < running {
				running, runs = rank, at
			}
		case record.TaskHeld, record.TaskStopped:
			if rank := orderRank(held.From); holding < 0 || rank < holding {
				holding, hold = rank, held
			}
		default:
			waits = true
		}
	}
	switch {
	case running >= 0:
		return runs, nil, true
	case holding >= 0:
		return phase.Held, hold, false
	case waits:
		return phase.Admitted, nil, false
	}
	return phase.Done, nil, false
}

// orderRank is where p stands in today's order (phase.Order), from 1, for issuePhaseOfTasks's rule:
// a step of a role the deployment defines at the place of implementing, and 0 for a phase before
// that order, the admitted of a task at no act, and for the no phase of a hold whose origin is
// unknown.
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
// nothing, a place and state that do not derive to (record.PhaseAt). It sets s's issue's running
// steps to the ones a fresh read of the issue gives with the task standing there, at to with no
// hold (runningAt), in the caller's transaction and before the caller's write of the issue
// (putScope, which writes the issue's copy where the one function puts it), so a caller that reads
// s after the move reads the steps a fresh read gives: the moved task's step at its new place, with
// the role and the phase of that place, and none for a task moved to no act, done or left. The
// steps are read with no hold, whatever hold the task carried into the move: each caller sets a
// hold after the move where it holds one, and a hold reads other steps than this read gives
// (record.RunningOf): a task's hold marks its step held (record.RunningStep.Held), and a parent's
// hold for its children from merging reads its step at its retro. So the move that holds its task
// reads them again under the hold it sets (arrive, readRunning). s's walk then stands where the
// task does, so s stands there too (TaskScope.standing), for whatever the caller reads of it after
// the move.
//
// A move to verifying is refused as a move to done is: its place and state must derive done
// (record.PhaseAt, which derives no verifying), the task done or left there, and the issue then
// stands in verifying over that done, its own state verifying once every task is done
// (ownStateAfter). Two moves reach verifying, each at the place a move to done of its kind names.
// The merge's (closeMerged, enterVerifying) moves the task that merges, done at its merge, the
// row's own place (Row.ToPlace): the task's work merged, and what the issue waits for is its
// close. The end of a next change with no pull request (endChange) moves every task of the
// change's run where it stands (Walk.Place), as a leave does, in the state leaveState gives: done,
// except that a task already left stays left. The issue's write keeps verifying over the done its
// tasks derive (derivedStanding).
//
// Starts from waiting or stopped join their inputs before an agent starts.
// Every other move clears the old wait. The issue's own state is derived from all its tasks.
func (e *Engine) moveTask(ctx context.Context, tx pgx.Tx, s *TaskScope, to phase.Phase, place record.TaskPlace, state record.TaskState) error {
	issue, w := &s.issue, &s.walk
	own := ownStateOf(to)
	if !w.Stored {
		if own == record.IssueStateNone {
			return fmt.Errorf("move %s to %s: its run has no plan rows, so it holds no task to move and stands only at admitted, done or verifying", issue.Key, to)
		}
		issue.OwnState, issue.Running = own, nil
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
		starts := state == record.TaskRunning && (w.State == record.TaskWaiting || w.State == record.TaskStopped)
		if err := e.store.MoveTask(ctx, tx, s.taskID, place, state); err != nil {
			return err
		}
		w.Place, w.State, w.HoldOriginUnknown, w.Wait, w.WaitSince = place, state, false, record.StepWaitNone, nil
		s.run = record.StepRef{}
		if starts && joinsNeeds(*w, issue.Key) {
			since := e.now()
			attempt, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, w.Task, since)
			if err != nil {
				return err
			}
			w.Wait, w.WaitSince, w.JoinAttempt = record.StepWaitJoin, &since, attempt
		}
	}
	if own != record.IssueStateNone {
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			return fmt.Errorf("move task %s of %s to %s: its plan rows are gone", w.Task, issue.Key, to)
		}
		own = ownStateAfter(own, walksOf(issue.Key, stored))
	}
	issue.OwnState = own
	running, err := e.runningAt(ctx, tx, *issue, to, nil)
	if err != nil {
		return err
	}
	issue.Running = running
	return nil
}

// ownStateOf is the issue's own state a move into to writes (record.Issue.OwnState): admitted,
// done and verifying are the issue's own, which no task row holds, and every phase of a task's
// line, a hold among them, is none of the issue's own.
func ownStateOf(to phase.Phase) record.IssueState {
	switch to {
	case phase.Admitted:
		return record.IssueAdmitted
	case phase.Done:
		return record.IssueDone
	case phase.Verifying:
		return record.IssueVerifying
	}
	return record.IssueStateNone
}

// ownStateAfter is the issue's own state a move of one of its tasks into a phase of the issue's
// own writes (moveTask), own being that phase's (ownStateOf), read from tasks, the walk of every
// task of the plan as the move leaves them: done and verifying only where every task is done or
// left (issuePhaseOfTasks answers done), so the move of one task of several to done while another
// waits, runs or is held leaves the issue standing where its tasks put it; admitted only where no
// task has left its wait (each waits at no act); and none otherwise. The issue is done only where
// the move of its last task closes it: the merge's, the close's on its checks (closeOnChecks) or a
// leave's (endTasks); and it waits in verifying only where the move of its task that merges, done
// at its merge, leaves each other task done, as the close wait reads it (enterVerifying,
// endChange).
func ownStateAfter(own record.IssueState, tasks []Walk) record.IssueState {
	switch own {
	case record.IssueDone, record.IssueVerifying:
		if at, _ := issuePhaseOfTasks(tasks); at == phase.Done {
			return own
		}
	case record.IssueAdmitted:
		if !slices.ContainsFunc(tasks, func(w Walk) bool { return w.State != record.TaskWaiting }) {
			return own
		}
	}
	return record.IssueStateNone
}

// runningAt is the running steps a fresh read of issue gives where it stands at at with hold
// (record.Store.RunningSteps over that standing, record.RunningOf, which gates the steps on where
// the issue stands), read in the caller's transaction from the plan rows: the read of a move
// (moveTask) and of a hold or a release a writer has just made (readRunning), before the write of
// the issue. The standing is the caller's argument and no field of issue, so nothing of the copy
// the one writer keeps (putStanding) is read or written here.
func (e *Engine) runningAt(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, hold *record.Hold) ([]record.RunningStep, error) {
	return e.store.RunningSteps(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: hold})
}

// joinsNeeds includes a task's new branch and every task with prerequisites.
func joinsNeeds(w Walk, key string) bool {
	return w.Branch != claim.IssueBranch(key) || len(w.Needs) > 0
}

// readRunning refreshes the steps at the task's canonical standing.
func (e *Engine) readRunning(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	running, err := e.running(ctx, tx, *s)
	if err != nil {
		return err
	}
	s.issue.Running = running
	return nil
}

// ReleaseHeldTasks writes each held task of issue's run (record.TaskHeld) free of its hold, with no
// hold reason and no unknown origin of one (record.Store.ReleaseTask): running again at its place
// where it stands at an act, and waiting at no act for its first act where it stands at none, in
// task id order; a run with no plan rows holds none. Each write that ends issue's hold with no task
// of its own and without a move of its task makes it, in its transaction and before the write of
// the issue: the adoption into another tree (moveIntoTree) and admission's re-admission at a new
// generation. The writes that end the hold of one task release that task alone, on its scope: the
// retry (retryPhase), which takes a task held at no act back into a wait for its first step
// (waitAtNoAct), and the start of a retro held for children (StartHeldRetro, releaseTask). A move
// of the task (moveTask) needs none, since a move of a held task ends its hold
// (record.Store.MoveTask). So a task held with its issue, as store migration
// 20261204000100_task_held holds the running task of each issue held at the upgrade, does not stay
// held once the issue's hold has ended.
func (e *Engine) ReleaseHeldTasks(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.State != record.TaskHeld {
			continue
		}
		if err := e.store.ReleaseTask(ctx, tx, task.ID); err != nil {
			return err
		}
	}
	return nil
}

// WriteIssue writes issue, the issue itself and never a scope of one of its tasks, which a step
// handler writes through putScope: the aggregate write of the workflow and of admission, and no
// other code of either package writes an issue. It gives no phase: it writes the issue where the
// one function puts it (derivedStanding, over the plan read in the caller's transaction, after any
// move of a task, and over the issue's own states the caller set: OwnState, Awaiting,
// ChildrenWait), through the one writer (putStanding), whatever the caller's copy of the phase
// names.
func (e *Engine) WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := e.writeIssue(ctx, tx, issue)
	return err
}

// writeIssue is WriteIssue, answering the issue as written: its copy at the standing the one
// function computed (putStanding), for a caller that reads the issue standing where the write put
// it in the same transaction (endChange's read of the close's wait in verifying).
func (e *Engine) writeIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, error) {
	walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return record.Issue{}, err
	}
	at, hold := derivedStanding(issue, walks)
	return e.putStanding(ctx, tx, issue, at, hold)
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
// its task's implementer, a task with no step of the type implementation, which needs other tasks
// and whose steps read the pull request Legion opens for it, has none, and a stored type that no
// plan gives may stand anywhere; each reaches that answer.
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

// returnsUnnamed says whether trigger is the fail of the step of w's stored task that stands in
// from, whose report names no step to return to (target the zero place): its work returns to the
// step its plan reads from the steps' recorded types (returnOf). A step with no step before it has
// no row of its fail in the table at all, and its task stops the same way.
func (w Walk) returnsUnnamed(from phase.Phase, trigger TriggerKind, target record.TaskPlace) bool {
	return w.Stored && returnsWork(trigger) && target == (record.TaskPlace{}) && failsIn(from, trigger)
}

// returnOf is the row the failed step of w's task, of the issue keyed key, standing in from moves
// by on trigger when its completion names no step to return to (returnsUnnamed): the return of its
// work to the step its plan reads from the steps' recorded types (returnTarget), at that step's
// place, or stops, where no step before it can take the work and the task stops instead
// (stopUnreturned). A task that stands at no place of from (Walk.placeIn), and a line that holds
// no row of the return, are errors: the first would otherwise stop the task as though no step
// before it could take the work. A run with no plan rows, and every other move, keeps row, whose
// target for a failed step is implementing, as today's line's.
func (w Walk) returnOf(key string, from phase.Phase, trigger TriggerKind, target record.TaskPlace, row Row, snapshot Snapshot) (Row, bool, error) {
	if !w.returnsUnnamed(from, trigger, target) {
		return row, false, nil
	}
	at, placed := w.placeIn(from)
	if !placed {
		return Row{}, false, fmt.Errorf("return the work of %s from %s, where task %s stands at %+v: its line %v holds no such return", key, from, w.Task, w.Place, w.Line)
	}
	to, found := w.returnTarget(at)
	if !found {
		return Row{}, true, nil
	}
	returned, ok := w.row(from, trigger, to, snapshot)
	if !ok {
		return Row{}, false, fmt.Errorf("return the work of %s from %+v to %+v: its line %v holds no such return", key, at, to, w.Line)
	}
	return returned, false, nil
}

// mergerReturnStops says whether a move of s's task on trigger from where the task stands
// (TaskScope.at, never the issue's copy, which can be another task's) to target is the merger's
// return of a task that takes a fix (record.Store.RunFixesCI, the fix rule's one read of the run's
// mark) and has no implementation step (noStepTakesTheWork): a move back from merging to
// implementing, the phase the merger's prompt names, or to a step of the task's line. No step can
// take the work back, since only an implementation step changes it, so the task stops as a task
// with no step to return to: the merger decides a failure during the merge, and its return of such
// a task ends in that stop. Neither the merge nor the task need hold a row of implementing for it:
// the stop moves the task nowhere. A move back to the retro, which a parent makes, returns the work
// to no step, and a task whose run takes no fix moves as it did before.
func (e *Engine) mergerReturnStops(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, target record.TaskPlace) (bool, error) {
	if trigger != TriggerBackward || s.at() != phase.Merging || !noStepTakesTheWork(s.walk) {
		return false, nil
	}
	if target.Kind != record.PlaceStep {
		return false, nil
	}
	return e.store.RunFixesCI(ctx, tx, s.issue.Key, s.issue.Generation)
}

// returnAct is what names a step to go back to: a completion (completionReport), a tester's, which
// the testing move uses if the check states fail its step, or a deployment role's fail; or a move
// back (backwardMove). This is the act as a refusal names it, Again what the caller sends again,
// Verb what the step at its place did, and Left what the refusal says the act changed. A
// completion's refusal is kept under its report's key (intake.ApplyFact, returnToOf), so it says
// the completion moved nothing rather than that nothing was recorded.
type returnAct struct{ This, Again, Verb, Left string }

var (
	completionReport = returnAct{This: "this completion", Again: "the completion", Verb: "ends with this completion", Left: "this completion moved nothing"}
	backwardMove     = returnAct{This: "this move", Again: "the move", Verb: "moves back", Left: "nothing was recorded"}
)

// returnStep is the one judge of a named place: the place of step n of w's task, which the
// completion or the move sent from the place at from names as the one its task returns to
// (returnTo), or why n cannot be a return (returnRefusal), which changes nothing. That place is a
// step of the task, or its retro or its merge, from which a move back is sent: every step ranks
// below the retro and the merge (record.TaskPlace.Rank), so each step of the task is earlier than
// either. An issue with no plan rows has no step to name, a place that is no step of the task's
// line now, nor its retro or its merge, names no place to return from, a place past the task's
// last step names no step of it, and the step at from itself or a later one is not earlier (the
// spec's words: a report that names a step of another task, or a step that is not earlier). The
// sentences take the route's shape for a returnTo it refuses before the workflow reads one (api's
// INVALID_RETURN_TO). from is off the line where a later version of the plan took its step away
// while the completion was on its way: the completion is of a run the daemon ended without it
// (leftItsPhase).
func returnStep(issue record.Issue, w Walk, from stepSite, n int, act returnAct) (record.TaskPlace, *returnRefusal) {
	noReturnTo := fmt.Sprintf("send %s again without returnTo", act.Again)
	if !w.Stored {
		return record.TaskPlace{}, &returnRefusal{cause: fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name",
			n, issue.Key), remedy: noReturnTo, left: act.Left}
	}
	at, ok := w.resolveSite(from)
	step := at.Kind == record.PlaceStep && at.Position >= 1 && at.Position <= len(w.Steps)
	if !ok || !step && at.Kind != record.PlaceRetro && at.Kind != record.PlaceMerge {
		return record.TaskPlace{}, &returnRefusal{cause: fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so %s names no step of the task to return to",
			n, w.Task, issue.Key, from.at, strings.Join(plan.Words(record.NamedSteps(w.Steps)), " "), act.This), remedy: noReturnTo, left: act.Left}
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
		return record.TaskPlace{}, &returnRefusal{cause: fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s %s",
			n, w.Task, issue.Key, len(w.Steps), sent, act.Verb), remedy: fmt.Sprintf("send %s again naming an earlier step of that task, or without returnTo", act.Again), left: act.Left}
	case named.Rank() >= at.Rank():
		return record.TaskPlace{}, &returnRefusal{cause: fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that %s",
			n, n, w.Steps[n-1].Role, w.Task, issue.Key, sent, act.Verb), remedy: fmt.Sprintf("send %s again naming an earlier step, or without returnTo", act.Again), left: act.Left}
	}
	return named, nil
}

// returnRefusal is why returnStep finds no step to return to: cause, what is wrong with the step
// the act named, remedy, what the agent sends instead, and left, what the act changed
// (returnAct.Left). The workflow's refusal (RETURN_REFUSED, returnToOf; BACKWARD_REFUSED,
// backwardReturn) tells the agent all three. A state event that meets the same cause later
// (namedReturn) moves the issue by the walk's default, so it logs the cause alone: no completion
// is refused there and none is to be sent again.
type returnRefusal struct {
	cause, remedy, left string
}

// message is the refusal as the workflow answers it.
func (r returnRefusal) message() string {
	return r.cause + "; " + r.remedy + "; " + r.left
}

// table is the table of w's line: Table for a run with no plan rows, which is TableOf(phase.Order)
// built once, and the table of the task's line with its places otherwise (StoredTableOf), with
// each join of its steps moving as one (joinedTable).
func (w Walk) table() []Row {
	if !w.Stored {
		return Table
	}
	return joinedTable(w.Line, w.Steps)
}

// reviewFails reads the run's recorded type, so changing the plan cannot recast a completed review.
func (w Walk) reviewFails(run record.Run) bool {
	return w.Stored && run.Ref.Task().String() == w.Task && run.Ref.Kind() == record.PlaceStep &&
		plan.Type(run.Kept.Type) == plan.TypeReview && run.Role != claim.RoleArchitect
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
