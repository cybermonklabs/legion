package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Walk is the line of phases an issue's run walks, and where its task stands on it. A run with
// plan rows (record.Store.Plan at the issue's generation) walks the line of its one task's steps
// (record.Line): each step runs as the phase of its role, step for a role the deployment defines,
// then Legion's own retro and merge. A run
// with none, which is every issue that ran before plan rows existed, walks today's line,
// phase.Order, as the steps of the task default (todaysSteps), with Stored false, and its table is
// Table, row for row. Every behaviour that differs from today reads Stored and nothing else; the
// steps of both are read the same way (placeOnWalk).
//
// Line and Steps are read only: an unstored walk's Line is phase.Order itself, and its Steps are
// todaysSteps itself.
type Walk struct {
	// Stored says whether the run has plan rows.
	Stored bool
	// Task is the id of the run's one task: the plan's, or defaultTask where the run has none,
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
	// Line is the phases the task walks: one for each step, then retro and merging.
	Line []phase.Phase
	// State and Place are where the task stands (record.PlanTask); zero where the run has no
	// plan rows, whose place is the issue's phase alone.
	State record.TaskState
	Place record.TaskPlace
	// StoppedReason is why a stopped task was stopped (record.PlanTask.StoppedReason), by its owner
	// or by a failed step; "" for a task that is not stopped.
	StoppedReason string
	// Version is the version of the plan in force (record.StoredPlan.Version): where the plan came
	// from, its document and its number, which the run's plan node names (planNode); zero where
	// the run has no plan rows.
	Version record.PlanVersion
}

// todaysSteps is the steps of the task default of a run with no plan rows, which walks today's
// line, phase.Order: the default steps of a project that names none (config.Project.RunsByDefault),
// never the configured project's, so such a run walks today's line whatever `default_steps` says,
// and its places, and the ids of its records, stay where the release before put them. Each takes
// the type of its role among Legion's own (record.BuiltinDeployment), whatever the deployment
// defines. They are read once.
var todaysSteps = planSteps(record.BuiltinDeployment, "", 0, defaultTask, config.Project{}.RunsByDefault())

// todaysWalk is the walk of a run with no plan rows: the task default walking todaysSteps on
// today's line, phase.Order, with Stored false.
func todaysWalk() Walk { return Walk{Task: defaultTask, Steps: todaysSteps, Line: phase.Order} }

// walk is the walk of issue's run: its plan rows, or today's line with Stored false
// (todaysWalk). Each step runs as the phase of its role (plan.RunsAs), so two steps of roles the
// deployment defines both run as step, at two places of the line. A run whose rows hold no task or
// more than one (record.StoredPlan.Task, the one rule for the task a run is on) is an error: no
// plan this release takes writes one (plan.Validate, plan.Supported).
func (e *Engine) walk(ctx context.Context, tx pgx.Tx, issue record.Issue) (Walk, error) {
	return readWalk(ctx, e.store, tx, issue)
}

// LineOf is the line of phases issue's run walks (Walk.Line), as store holds it in tx: the one
// order a reader outside the engine names the task's steps in, such as the news of an approved
// design, whose answer for an issue in accepting names the phases a move back reaches
// (acceptingAnswer).
func LineOf(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) ([]phase.Phase, error) {
	w, err := readWalk(ctx, store, tx, issue)
	return w.Line, err
}

// readWalk is the walk of issue's run as store holds it in tx (walk).
func readWalk(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) (Walk, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return todaysWalk(), err
	}
	task, err := stored.Task()
	if err != nil {
		return Walk{}, fmt.Errorf("walk %s: %w", issue.Key, err)
	}
	steps := stored.Steps[task.Task]
	return Walk{Stored: true, Task: task.Task, Branch: task.BranchOf(issue.Key), Text: task.BlockText, Steps: steps, Needs: task.Needs, Line: record.Line(steps),
		State: task.State, Place: task.Place, StoppedReason: task.StoppedReason, Version: stored.Version}, nil
}

// PlaceOf is the first place of w's line that runs as p, the place of the first position of the
// line that holds p (record.PlaceOn): the step of the line that runs as p, at its place from 1, or the
// retro or the merge at place 0. A phase the line does not hold has no place. Two steps that run as
// step are two places, so a reader of where the task stands reads placeIn, and PlaceOf serves a
// phase that stands once in its line.
func (w Walk) PlaceOf(p phase.Phase) (record.TaskPlace, bool) {
	return record.PlaceOn(w.Line, p)
}

// placeIn is where w's task stands while its issue stands in p: for a stored walk, w.Place where
// the phase it derives for a running task (record.PhaseAt) is p, and no place otherwise; for a
// walk with no plan rows, and for a stored task at no act whose issue already stands in a step
// (plan rows written while the issue stood there, before any move named a place), the place of p
// on the line (PlaceOf), the first that runs as p. moveTask keeps w.Place with the issue's phase,
// so a caller that reads the walk and the issue in one transaction finds one place.
func (w Walk) placeIn(p phase.Phase) (record.TaskPlace, bool) {
	if !w.Stored || w.Place.Kind == "" {
		return w.PlaceOf(p)
	}
	if record.PhaseAt(w.Line, w.Place, record.TaskRunning) != p {
		return record.TaskPlace{}, false
	}
	return w.Place, true
}

// steps is the part of the line each step runs: all of it but the retro and the merge
// (record.LineSteps).
func (w Walk) steps() []phase.Phase {
	return record.LineSteps(w.Line)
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

// moveTask is the one writer of where a task stands: it moves w's task to place in state
// (record.Store.MoveTask), the place the caller names for the move into to, and refuses, writing
// nothing, a place and state that do not derive to (record.PhaseAt). It sets issue.Phase to to
// and issue.Running to the running steps a fresh read of the issue standing there gives
// (record.Store.RunningSteps), in the caller's transaction and before the caller's write of issue
// (WriteIssue), so a caller that reads the issue after the move reads the steps a fresh read
// gives: the moved task's step at its new place, with the role and the phase of that place, and
// none for a task moved to no act, done or left. The steps are read with no hold, whatever hold
// issue carries into the move: each caller clears that hold after the move, or sets one from the
// phase the move reached, and a hold from that phase reads the same steps, whether a step is held
// being the issue's hold. w then stands where the task does, for whatever the caller reads of it
// after the move. A run with no plan rows has no task to move: issue.Phase is to, as it always
// was, and its one running step stands at to (record.RunningOf). A move to where the task already
// stands writes nothing.
func (e *Engine) moveTask(ctx context.Context, tx pgx.Tx, issue *record.Issue, w *Walk, to phase.Phase, place record.TaskPlace, state record.TaskState) error {
	if !w.Stored {
		issue.Phase = to
		issue.Running = record.RunningOf(unheld(*issue), false, nil)
		return nil
	}
	if derived := record.PhaseAt(w.Line, place, state); derived != to {
		return fmt.Errorf("move task %s of %s to %s at %+v: that place of its line %v runs as %q", w.Task, issue.Key, to, place, w.Line, derived)
	}
	if place != w.Place || state != w.State {
		if err := e.store.MoveTask(ctx, tx, issue.Key, issue.Generation, w.Task, place, state); err != nil {
			return err
		}
		w.Place, w.State = place, state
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

// WriteIssue writes issue (record.Store.PutIssue), and is the one write of an issue of the workflow
// and of admission: no other code of either package calls a store's PutIssue. issues.phase and the
// place of the run's task are two records of where the issue stands, and WriteIssue refuses a
// write in which they disagree: the issue stands in the phase its task's place and state derive
// (record.PhaseAt), a hold overlays that phase and names it (record.StandsAt), and a root that
// waits on a person
// before its first step stands in awaiting_person over the admitted of a task at no act. That root
// stands there itself: no hold is from awaiting_person, which the issues table refuses
// (issues_held_from_check), so a hold that names it is refused here too. A parent that waits on its
// open Dispatch children stands in awaiting_children over the phase of the start it holds
// (record.ChildrenWait.Start), where its task stands (awaitChildren), as a hold overlays the phase
// it is from: no hold is from awaiting_children either (issues_children_wait_shape). It reads
// the walk in the caller's transaction, after any move of the task (moveTask), so a write that
// names its phase itself is checked against the store and not against the caller's copy: one read
// of issue_plans for a run with no plan rows, which has only its phase and is not checked, and
// three reads (issue_plans, plan_tasks, plan_steps) for a run with plan rows. A workflow move
// writes through writeIssueOn instead, on the walk it read once and moved.
func (e *Engine) WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.writeIssueOn(ctx, tx, issue, w)
}

// writeIssueOn is WriteIssue's check and write on w, the walk of issue's run as the caller holds
// it: WriteIssue's own read, or a workflow move, which read w and moved its task on it (moveTask),
// so w is where the store holds the task: moveTask writes the place and the state it sets on w,
// in the same transaction.
func (e *Engine) writeIssueOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) error {
	if w.Stored {
		at, task := record.StandsAt(issue), record.PhaseAt(w.Line, w.Place, w.State)
		stands := string(at)
		switch {
		case issue.Phase == phase.AwaitingChildren && issue.ChildrenWait != nil:
			at = issue.ChildrenWait.Start
			stands = "awaiting_children, holding the start of " + string(at)
		case at != issue.Phase:
			stands = "held from " + stands
		}
		if at != task && (issue.Phase != phase.AwaitingPerson || task != phase.Admitted) {
			return fmt.Errorf("put %s at generation %d: it stands in %s, and its task %s is %s at %+v, which stands in %s",
				issue.Key, issue.Generation, stands, w.Task, w.State, w.Place, task)
		}
	}
	return e.store.PutIssue(ctx, tx, issue)
}

// row is the row of w's table that moves an issue standing in from on trigger, into target where
// a target is named (the zero place names none), whose guard admits snapshot: the row out of the
// place w's task stands at in from (Row.FromPlace, Walk.placeIn) and into target (Row.ToPlace),
// so two steps that run as one phase take their own rows. A walk with no plan rows walks today's
// line, where each phase stands at one place, so its rows are today's by their phases alone. A
// stored walk's table holds a return from each step to each step before it (StoredTableOf), so a
// failed step returns its work to the step its plan reads (returnTarget, or the step a completion
// names), which is an earlier step of the task's line but not always implementing.
func (w Walk) row(from phase.Phase, trigger TriggerKind, target record.TaskPlace, snapshot Snapshot) (Row, bool) {
	named := target != (record.TaskPlace{})
	at, _ := w.placeIn(from)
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

// lostAt says whether place is a step of w's task whose role d does not define: a role the
// deployment lost, whose step no role may start. Legion's own roles are in every deployment
// (config.Config.Deployment, and New's default), so only a role of a deployment's own can be lost.
func (w Walk) lostAt(place record.TaskPlace, d plan.Deployment) (record.TaskPlace, bool) {
	role := record.StepRoleAt(w.Steps, place)
	if !w.Stored || role == "" || d.Defines(string(role)) {
		return record.TaskPlace{}, false
	}
	return place, true
}

// lostStep is the first step w's task still has to run whose role d does not define (lostAt): the
// step it stands at and each after it, or every step of a task at no act; none for a task at its
// retro or its merge, done, left or stopped.
func (w Walk) lostStep(d plan.Deployment) (record.TaskPlace, bool) {
	if !w.Stored || w.State != record.TaskRunning && w.State != record.TaskWaiting {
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

// lostFrom is the first step of w's task from step first on whose role d does not define (lostAt).
func (w Walk) lostFrom(first int, d plan.Deployment) (record.TaskPlace, bool) {
	for n := first; n <= len(w.Steps); n++ {
		if lost, ok := w.lostAt(record.TaskPlace{Kind: record.PlaceStep, Position: n}, d); ok {
			return lost, true
		}
	}
	return record.TaskPlace{}, false
}
