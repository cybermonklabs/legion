package workflow

import (
	"context"
	"fmt"
	"slices"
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
// (record.Line): each step runs as the phase of its role, then Legion's own retro, and its merge
// where the issue has a pull request record (a task whose issue has none is done when its retro
// ends, TableOf). A run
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
	// Text is the text of the task's block (record.PlanTask.BlockText), which a step's worker is
	// told (standingPart); "" where the run has no plan rows.
	Text string
	// Steps are the task's steps, by place from 1: todaysSteps where the run has no plan rows.
	Steps []record.PlanStep
	// Needs are the tasks the task needs, each by its id (record.PlanTask.Needs), which the run's
	// plan node carries (planNode); nil where it needs none or the run has no plan rows.
	Needs []string
	// Line is the phases of the task's line: one for each step, then retro and merging, which a
	// task whose issue has no pull request record does not walk: its retro moves it to done.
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
// today's line, phase.Order, with Stored false.
func todaysWalk() Walk { return Walk{Task: defaultTask, Steps: todaysSteps, Line: phase.Order} }

// walk is the walk of issue's run: its plan rows, or today's line with Stored false
// (todaysWalk). Each step runs as the phase of its role (plan.RunsAs). A run whose rows hold no
// task or more than one (record.StoredPlan.Task, the one rule for the task a run is on) is an
// error: no plan this release takes writes one (plan.Validate, plan.Supported).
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
	return Walk{Stored: true, Task: task.Task, Text: task.BlockText, Steps: steps, Needs: task.Needs, Line: record.Line(steps), State: task.State,
		Place: task.Place, StoppedReason: task.StoppedReason, Version: stored.Version, Roles: stored.Roles}, nil
}

// PlaceOf is the first place of w's line that runs as p: the step of the line that runs as p, at
// its place from 1, or the retro or the merge at place 0. A phase the line does not hold has no
// place. Two steps that run as step are two places, so a reader of where the task stands reads
// placeIn, and PlaceOf serves a phase that stands once in its line.
func (w Walk) PlaceOf(p phase.Phase) (record.TaskPlace, bool) {
	switch p {
	case phase.Retro:
		return record.TaskPlace{Kind: record.PlaceRetro}, true
	case phase.Merging:
		return record.TaskPlace{Kind: record.PlaceMerge}, true
	}
	if at := slices.Index(w.steps(), p); at >= 0 {
		return record.TaskPlace{Kind: record.PlaceStep, Position: at + 1}, true
	}
	return record.TaskPlace{}, false
}

// AgentAt is the name of the agent that does the work of place on w (record.Worker.Name), the one
// place the workflow names a step's agent: for a step, the agent of that step, so the steps of one
// key name one agent; for the retro, the agent that does it (record.PlaceWorker). It is "" for the
// merge, for a walk with no plan rows, where the agent is the owner (OwnerAt), whose claim is no
// name on the issue, and for a place the task does not hold: there the role stands for the agent
// (Engine.stepToken).
func (w Walk) AgentAt(place record.TaskPlace) claim.Agent {
	if !w.Stored {
		return ""
	}
	worker, _ := w.workerAt(place)
	return worker.Name(w.Steps)
}

// agentIDAt is the identity of the agent that does the work of place on w (plan.Agent.ID), the
// agent AgentAt names, of the same worker (workerAt): the agent of its key or of its own task and
// place. It is "" where AgentAt is: for the merge, for a walk with no plan rows, where the owner does
// the place and for a place the task does not hold. A start of the work of place names it
// (record.SuperviseRequest.Agent), and the claim it reaches starts in a new session where its
// session is another agent's (supervise.Claim.SessionAgent). AgentAt names the agent whose claim
// the start runs on (Engine.stepToken), and both read the one rule of who works a place
// (record.PlaceWorker), so the two are always one agent.
func (w Walk) agentIDAt(place record.TaskPlace) plan.AgentID {
	if !w.Stored {
		return ""
	}
	worker, ok := w.workerAt(place)
	if !ok || worker.Owner() || worker.Step < 1 {
		return ""
	}
	return worker.Agent.ID()
}

// stepAt is the stored step whose agent does the work of place on w, read from the same worker
// (workerAt, record.PlaceWorker) AgentAt and agentIDAt read: for a step, that step, and for the
// retro the task's last step of the type implementation, which runs it. A walk with no plan rows
// holds none, and neither does the merge, a place the task does not hold or the owner's retro of a
// task with no step of that type. A start reads the session the step names its agent leaves from
// it (Engine.leaveSession), and the stop of a lost role the agent's name (lostAt).
func (w Walk) stepAt(place record.TaskPlace) (record.PlanStep, bool) {
	if !w.Stored {
		return record.PlanStep{}, false
	}
	worker, ok := w.workerAt(place)
	if !ok || worker.Step < 1 || worker.Step > len(w.Steps) {
		return record.PlanStep{}, false
	}
	return w.Steps[worker.Step-1], true
}

// OwnerAt says whether the agent that does the work of place on w, a stored walk, is the owner of
// its task: a step of the key owner, or the retro of a task whose retro is the owner's
// (record.PlaceWorker). The engine runs such a place by the architect that owns the issue now
// (Engine.ownerAgent), never by a worker. It is the one statement of "the owner works this place"
// the workflow reads.
func (w Walk) OwnerAt(place record.TaskPlace) bool {
	if !w.Stored {
		return false
	}
	worker, ok := w.workerAt(place)
	return ok && worker.Owner()
}

// workerAt is who works place of w's task, read from its steps (record.PlaceWorker); a walk with no
// plan rows reads todaysSteps, whose last step of the type implementation is the implementer's.
func (w Walk) workerAt(place record.TaskPlace) (record.Worker, bool) {
	return record.PlaceWorker(w.Task, place, w.Steps)
}

// implementationPlace is the place of the step whose agent does the implementation work of w's
// task where it stands at place (workPlace of the role implementer): the last step of the type
// implementation (record.PlanStep.Type) at or before place, and where none stands there - a task
// sent back to a step before every step of that type, or a place its line does not hold - the
// task's last step of that type, whose agent made the head the task stands on. That agent is asked
// to merge the base forward (mergeForward) and is told what CI said of its head (tellChecks), each
// on the claim the start of its step names (Engine.implementationAgent). At the retro, which stands
// past every step, it is the task's last step of that type, whose agent runs the retro (AgentAt,
// record.PlaceWorker); at a step it can be an earlier step of that type, whose agent need not.
// A walk with no plan rows names its implementer's step. ok is false for a task with no step of
// that type.
func (w Walk) implementationPlace(place record.TaskPlace) (record.TaskPlace, bool) {
	return w.workPlace(place, claim.RoleImplementer)
}

// workPlace is the place of the step whose agent does the work of role, one of Legion's roles of a
// step, in w's task where it stands at place, the one rule of that agent whatever its step's role
// is called: a step of role's type (plan.BuiltinRole) whose role is role itself or a role the
// deployment or the plan defines, and never another of Legion's roles, so the reviewer's work is
// never the acceptance's, whose type is review too. It is the last such step at or before place, so
// a step of that work is its own, and every step stands before the retro and the merge; where none
// stands there, it is the task's last such step. ok is false for a task with no such step, and for
// a role that is none of Legion's roles of a step.
func (w Walk) workPlace(place record.TaskPlace, role claim.Role) (record.TaskPlace, bool) {
	def, ok := plan.BuiltinRole(string(role))
	if !ok {
		return record.TaskPlace{}, false
	}
	reached := len(w.Steps)
	if place.Kind == record.PlaceStep && place.Position >= 1 && place.Position <= len(w.Steps) {
		reached = place.Position
	}
	last := 0
	for i := len(w.Steps) - 1; i >= 0; i-- {
		step := w.Steps[i]
		if step.Type != def.Type {
			continue
		}
		if _, legion := plan.BuiltinRole(step.Role); legion && step.Role != def.Name {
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
// Engine.implementationAgent reads it): implementing on today's steps, or a step of the type
// implementation under another role's name, which runs as step. There the work a merge forward
// needs is already where the issue stands (mergeForward), and a move in drops the merge forward
// the record holds (mergeForwardOnEntry). The retro, which that agent also runs (AgentAt), is not
// that step: the retro is an assignment of its own.
func (w Walk) atImplementation(at phase.Phase) bool {
	place, _ := w.placeIn(at)
	step, ok := w.implementationPlace(place)
	return ok && step == place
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

// rowRead is the task and the place of w a role's row is read at (record.PhaseRowAt): w's task
// and place, or, for a stored task at no act whose issue stands in standsIn, the first place of
// standsIn on its line (PlaceOf), as placeIn reads it. A walk with no plan rows reads no task, so
// each role reads its one row (record.PhaseRowOf).
func (w Walk) rowRead(standsIn phase.Phase) (string, record.TaskPlace) {
	if !w.Stored {
		return "", record.TaskPlace{}
	}
	if w.Place.Kind == "" {
		at, _ := w.PlaceOf(standsIn)
		return w.Task, at
	}
	return w.Task, w.Place
}

// completionRow is the row of rows of the run role's completion serving entry reports
// (record.CompletionRow), read where w's task stands (rowRead): where role works that place
// (works), its row there; otherwise the row of the entry it serves, else role's row now.
func (w Walk) completionRow(rows []record.PhaseRow, role claim.Role, entry int64, works bool, standsIn phase.Phase) record.PhaseRow {
	task, at := w.rowRead(standsIn)
	return record.CompletionRow(rows, role, entry, works, task, at, w.Steps)
}

// runPlace is the place on w of the run row holds, a run of reported: the retro and the merge at
// their places, and a step at the step the row ran (record.PhaseRow.StepPlace), so a report of a
// role that stands at two steps is the report of the step whose run it is, whichever place the
// task stands at now. A row of no step, one a new generation cleared or the release before wrote,
// is the role's one row, at its place nearest where the task stands (record.RunPlace). ok is
// false for a row of another task, and for a step w's line no longer runs as reported with the
// row's role there, as after a later version of the plan took it away. A walk with no plan rows
// holds each phase once (PlaceOf).
func (w Walk) runPlace(row record.PhaseRow, reported phase.Phase) (record.TaskPlace, bool) {
	if !w.Stored {
		return w.PlaceOf(reported)
	}
	switch {
	case row.StepTask != "" && row.StepTask != w.Task:
		return record.TaskPlace{}, false
	case reported == phase.Retro:
		return record.TaskPlace{Kind: record.PlaceRetro}, true
	case reported == phase.Merging:
		return record.TaskPlace{Kind: record.PlaceMerge}, true
	}
	place := record.RunPlace(row, w.Task, w.Place, w.Steps)
	if place < 1 || place > len(w.Steps) || w.Line[place-1] != reported || claim.Role(w.Steps[place-1].Role) != row.Role {
		return record.TaskPlace{}, false
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: place}, true
}

// steps is the part of the line each step runs: all of it but the retro and the merge
// (record.LineSteps).
func (w Walk) steps() []phase.Phase {
	return record.LineSteps(w.Line)
}

// MovesBack says whether row moves w's task back by the task's own order. A stored walk compares
// the row's two places (record.TaskPlace.Rank): an earlier step by its place, every step before the
// retro, the retro before the merge, so a move from step 3 back to step 2 goes back though both run
// as step.
// A run with no plan rows walks today's line, so this is phase.MovesBack of the row's two phases
// for it. A task in another order than today's so counts its move back from testing to reviewing
// (the steps `implementer reviewer tester`), and not the review's approval from reviewing to
// testing, which moves it on.
func (w Walk) MovesBack(row Row) bool {
	if !w.Stored {
		return phase.MovesBack(row.From, row.To)
	}
	return row.ToPlace.Kind != "" && row.ToPlace.Rank() < row.FromPlace.Rank()
}

// passedStep says whether the step of w's task that runs as p stands before the place the task
// stands at while its issue stands in at (placeIn): the implementer's work behind a later step, or
// the reviewer's review an issue past it stands on. It compares places (record.TaskPlace.Rank), so
// it reads a task whose steps of roles the deployment defines all run as step as the stored table
// does (MovesBack). A phase the line does not hold, and an issue that stands at no place of the
// line, passed nothing. Where two steps run as p it reads the first (PlaceOf), which is what its
// readers ask of implementing and reviewing, either of which can stand at two steps: whether any
// such step stands behind the place the task stands at.
func (w Walk) passedStep(at, p phase.Phase) bool {
	here, standing := w.placeIn(at)
	there, held := w.PlaceOf(p)
	return standing && held && there.Rank() < here.Rank()
}

// passedImplementation says whether w's task, while its issue stands in at, stands past the step
// whose agent does its implementation work there (implementationPlace from placeIn, as
// atImplementation reads it): the step of that type the task left behind, as passedStep reads the
// implementer's step on today's steps, whatever the role of that step is called. An issue that
// stands at no place of the line passed nothing.
func (w Walk) passedImplementation(at phase.Phase) bool {
	here, standing := w.placeIn(at)
	step, ok := w.implementationPlace(here)
	return standing && ok && step.Rank() < here.Rank()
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

// mergeForwardStands is where a merge forward stands for issue's task on w at place, the place it
// stands at (classify.MergeForwardStands): at its implementation step (implementationStart) or a
// place after it, and, once the task's run has reached that step (implementationReached), at any
// place, so a move back to a step before it keeps the merge forward. It reads the issue's phases
// rows only for a place before that step, where the place alone does not decide. reached is the
// answer for classify.MergeStateReadOwed, which reads the same rule.
func (e *Engine) mergeForwardStands(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place record.TaskPlace) (start record.TaskPlace, reached bool, err error) {
	start = w.implementationStart()
	if place.Started() && start.Started() && place.Rank() < start.Rank() {
		reached, err = e.implementationReached(ctx, tx, issue, w, start)
	}
	return start, reached, err
}

// implementationReached says whether issue's run of w's task has reached the task's first step of
// the type implementation, at start: that step's phases row of this run holds an entry, which the
// step's start raises (enter). A row of this run of a stored task names the step (its StepTask
// and StepPlace), since a new generation clears both; a run with no plan rows has one row for each
// role, whose entry's task a new generation clears (record.Store.ClearGeneration).
func (e *Engine) implementationReached(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, start record.TaskPlace) (bool, error) {
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	role := claim.Role(w.Steps[start.Position-1].Role)
	if !w.Stored {
		row := record.PhaseRowOf(rows, role)
		return row.Entry > 0 && row.EntryTask != "", nil
	}
	return slices.ContainsFunc(rows, func(row record.PhaseRow) bool {
		return row.Role == role && row.StepTask == w.Task && row.StepPlace == start.Position && row.Entry > 0
	}), nil
}

// moveTask is the one writer of where a task stands: it moves w's task to place in state
// (record.Store.MoveTask), the place of the row that moves it: a move to done passes the place the
// task keeps, and a move to admitted, where a task waits for its first step (waitForFirstStep), no
// place, the task at no act. It sets issue.Phase to the phase that place derives (record.PhaseAt),
// which must be to, issue.StepRole to the role of the step at that place ("" at the retro, the
// merge or no act) and issue.PlaceRole to the role of the claim that works it (Walk.PlaceRole), in
// the caller's transaction and before the caller's write of issue (WriteIssue), so a caller that
// reads the issue after the move reads the roles a fresh read gives.
// w then stands where the task does, for whatever the caller reads of it after the move. A run
// with no plan rows has no task to move, and issue.Phase is to, as it always was. A move to where
// the task already stands writes nothing. The caller clears or keeps issue.Hold itself.
func (e *Engine) moveTask(ctx context.Context, tx pgx.Tx, issue *record.Issue, w *Walk, to phase.Phase, place record.TaskPlace, state record.TaskState) error {
	if !w.Stored {
		issue.Phase = to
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
	issue.StepRole = ""
	if step, ok := w.planStepAt(place); ok {
		issue.StepRole = claim.Role(step.Role)
	}
	issue.PlaceRole = w.PlaceRole(place)
	return nil
}

// PlaceRole is the role of the claim that works place on w, a stored walk (record.Worker.ClaimRole):
// the architect where the agent there is the owner of the task (OwnerAt: a step of the key owner,
// or a retro the owner does), the step's own role at any other step (acceptance for a fresh agent
// of acceptance, and a role the deployment or the plan defines as itself), and at the retro the
// role of the agent that does it (record.PlaceWorker); "" for the merge, for no act, and for a
// walk with no plan rows. It is the rule the store's read of the issue states again in SQL
// (record.Issue.PlaceRole), which a test holds to this one.
func (w Walk) PlaceRole(place record.TaskPlace) claim.Role {
	if !w.Stored {
		return ""
	}
	worker, ok := w.workerAt(place)
	if !ok {
		return ""
	}
	return worker.ClaimRole()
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
// four reads (issue_plans, plan_tasks, plan_steps, plan_roles) for a run with plan rows. A workflow
// move writes through writeIssueOn instead, on the walk it read once and moved.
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
// in the same transaction. A write that holds the issue, releases its hold or takes it out of the
// workflow ends or opens again a merge forward asked of its owner (issueWritten), read before the
// write replaces the record it reads.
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
	if err := e.issueWritten(ctx, tx, issue); err != nil {
		return err
	}
	return e.store.PutIssue(ctx, tx, issue)
}

// row is the row of w's table that moves an issue standing in from on trigger, into target where
// a target is named (the zero place names none), whose guard admits snapshot. A stored walk takes
// the row out of the place its task stands at (Row.FromPlace) and into target (Row.ToPlace), so
// two steps that run as one phase take their own rows; its table holds a return from each step
// to each step before it (StoredTableOf), so a failed step returns its work to the step its plan
// reads (returnTarget, or the step a completion names), which is an earlier step of the task's
// line but not always implementing. A walk with no plan rows reads no place of a row: its target
// is the phase that place derives on today's line.
func (w Walk) row(from phase.Phase, trigger TriggerKind, target record.TaskPlace, snapshot Snapshot) (Row, bool) {
	named := target != (record.TaskPlace{})
	for _, row := range w.table() {
		if row.From != from || row.Trigger != trigger || (row.Guard != nil && !row.Guard(snapshot)) {
			continue
		}
		if w.Stored && (row.FromPlace != w.Place || named && row.ToPlace != target) {
			continue
		}
		if !w.Stored && named && row.To != record.PhaseAt(w.Line, target, record.TaskRunning) {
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

// returnTarget is the place the failed step of w's task, standing at w.Place, returns the work to
// when the completion names none (record.ReturnTarget): the first step before it whose recorded
// type is implementation. ok is false where no step before it has that type: the task then stops
// (stopUnreturned).
func (w Walk) returnTarget() (record.TaskPlace, bool) {
	if w.Place.Kind != record.PlaceStep {
		return record.TaskPlace{}, false
	}
	to, ok := record.ReturnTarget(w.Steps, w.Place.Position)
	if !ok {
		return record.TaskPlace{}, false
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: to}, true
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
// step its plan reads from the steps' recorded types (returnTarget), or stops, where no step
// before it can take the work and the task stops instead (stopUnreturned). A run with no plan
// rows, and every other move, keeps row, whose target for a failed step is implementing, as
// today's line's.
func (w Walk) returnOf(issue record.Issue, trigger TriggerKind, target record.TaskPlace, row Row, snapshot Snapshot) (Row, bool, error) {
	if !w.returnsUnnamed(issue, trigger, target) {
		return row, false, nil
	}
	to, found := w.returnTarget()
	if !found {
		return Row{}, true, nil
	}
	returned, ok := w.row(issue.Phase, trigger, to, snapshot)
	if !ok {
		return Row{}, false, fmt.Errorf("return the work of %s from %+v to %+v: its line %v holds no such return", issue.Key, w.Place, to, w.Line)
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
// or the move of the step standing at from names as the one its task returns to (returnTo), or why
// it is refused, which changes nothing: an issue with no plan rows has no step to name, a step that
// runs no step of the task's line now names no step to return from, a place past the task's last
// step names no step of it, and the step at from itself or a later one is not earlier (the spec's
// words: a report that names a step of another task, or a step that is not earlier). The sentences
// take the route's shape for a returnTo it refuses before the workflow reads one (api's
// INVALID_RETURN_TO). from is off the line where a later version of the plan took its step away
// while the report was on its way: the report is of a run the daemon ended without it
// (leftItsPhase), and the route takes returnTo on every fail of a step's worker.
func returnStep(issue record.Issue, w Walk, from stepSite, n int, act returnAct) (record.TaskPlace, string) {
	if !w.Stored {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send %s again without returnTo; %s",
			n, issue.Key, act.Again, act.Left)
	}
	at, ok := w.resolveSite(from)
	if _, step := w.planStepAt(at); !ok || !step {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so %s names no step of the task to return to; send %s again without returnTo; %s",
			n, w.Task, issue.Key, from.at, strings.Join(plan.Words(record.NamedSteps(w.Steps)), " "), act.This, act.Again, act.Left)
	}
	role := w.Steps[at.Position-1].Role
	switch {
	case n > len(w.Steps):
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose step %d (%s) %s; send %s again naming an earlier step of that task, or without returnTo; %s",
			n, w.Task, issue.Key, len(w.Steps), at.Position, role, act.Verb, act.Again, act.Left)
	case n >= at.Position:
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before step %d (%s), the step that %s; send %s again naming an earlier step, or without returnTo; %s",
			n, n, w.Steps[n-1].Role, w.Task, issue.Key, at.Position, role, act.Verb, act.Again, act.Left)
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: n}, ""
}

// lostAt says whether the work of place on w's task is lost to d (lostWork), answering place where
// it is.
func (w Walk) lostAt(place record.TaskPlace, d plan.Deployment) (record.TaskPlace, bool) {
	if _, _, lost := w.lostWork(place, d); lost {
		return place, true
	}
	return record.TaskPlace{}, false
}

// lostWork says whether the work of place on w's task is lost to d, and why, in the words the
// task's stop gives (lostStop), with the role the stop's notice names: a step whose role's name
// nobody defines for the issue (plan.RoleOf: neither d nor the plan in force, Roles), a role the
// deployment lost, whose step no role may start (stopLostRole); a step whose role the plan in
// force defines with a model d does not list (plan.Deployment.Lists), a model the deployment no
// longer lists; or a step, or the retro, whose agent is named for a role nobody defines for the
// issue (lostAgent over deployment). An agent runs in the slot of its name (claim.Token.Slot),
// taken from the role of its first step (record.NameAgents), whatever role its step has now, so
// an agent named for a role the deployment lost has no slot in a pod the deployment builds, and
// its launch waits for a pod that never comes. Legion's own roles are in every deployment
// (config.Config.Deployment, and New's default), and a role of the plan is kept with the version
// that defines it, so only a role of a deployment's own can be lost. register_plan judged a plan
// role's model against the models listed then, and the role, carried into each later generation
// (record.Store.CarryPlan), keeps it while the settings change under it.
func (w Walk) lostWork(place record.TaskPlace, d plan.Deployment) (why, role string, lost bool) {
	if !w.Stored {
		return "", "", false
	}
	if step, ok := w.planStepAt(place); ok {
		switch def, source := plan.RoleOf(step.Role, w.planRole(step.Role), d); {
		case source == plan.SourceNone:
			return fmt.Sprintf("step %d names the role %s, which the deployment no longer defines", place.Position, step.Role), step.Role, true
		case source == plan.SourcePlan && !d.Lists(def.Model):
			return fmt.Sprintf("step %d names the role %s, whose model %s the deployment no longer lists; %s",
				place.Position, step.Role, def.Model, d.Listed()), step.Role, true
		}
	}
	if step, ok := w.stepAt(place); ok && lostAgent(step.AgentName(), w.deployment(d)) {
		name := string(step.AgentName())
		work := fmt.Sprintf("step %d", place.Position)
		if place.Kind == record.PlaceRetro {
			work = "the retro"
		}
		return fmt.Sprintf("%s is the work of the agent %s, which runs in the slot of the role %s, which the deployment no longer defines", work, name, name), name, true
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
// the issue defines (planDeployment), so a step of a role of the plan, and an agent named for one,
// is no work the deployment lost (lostRole, lostAgent, lostSlot).
func (w Walk) deployment(d plan.Deployment) plan.Deployment {
	return planDeployment(record.PlanRoles(w.Roles), d)
}

// planDeployment is d with each role of roles, the roles a plan in force defines, as a role a step
// can name (plan.RolesOf, which reads a role of the plan before the deployment's of its name).
func planDeployment(roles []plan.PlanRole, d plan.Deployment) plan.Deployment {
	if len(roles) == 0 {
		return d
	}
	return plan.Deployment{Roles: plan.RolesOf(plan.Plan{Roles: roles}, d), Models: d.Models}
}

// lostStep is the first work w's task still has to do that d lost (lostAt): the step it stands at
// and each after it, then the retro, or all of them for a task at no act; the retro alone for a
// task at its retro; none for a task at its merge, done, left or stopped.
func (w Walk) lostStep(d plan.Deployment) (record.TaskPlace, bool) {
	if !w.Stored || w.State != record.TaskRunning && w.State != record.TaskWaiting {
		return record.TaskPlace{}, false
	}
	first := 1
	switch w.Place.Kind {
	case record.PlaceStep:
		first = w.Place.Position
	case record.PlaceRetro:
		return w.lostAt(w.Place, d)
	case record.PlaceMerge:
		return record.TaskPlace{}, false
	}
	return w.lostFrom(first, d)
}

// lostFrom is the first work of w's task from step first on that d lost (lostAt): a step, or after
// the last step the retro. lostStep reads it from where a task that runs stands; a stopped task's
// end of its stop reads it from step 1, since all of the task's work is still to do once it goes on
// (keepLostStop).
func (w Walk) lostFrom(first int, d plan.Deployment) (record.TaskPlace, bool) {
	for n := first; n <= len(w.Steps); n++ {
		if lost, ok := w.lostAt(record.TaskPlace{Kind: record.PlaceStep, Position: n}, d); ok {
			return lost, true
		}
	}
	return w.lostAt(record.TaskPlace{Kind: record.PlaceRetro}, d)
}

// reviewFails says whether the step at w.Place, whose fail is the move, counts a review round
// toward review_round_cap: a step of the type review whose agent is not the owner, since the
// owner's own step reviews nothing another agent wrote.
func (w Walk) reviewFails() bool {
	step, ok := w.planStepAt(w.Place)
	return w.Stored && ok && step.Type == plan.TypeReview && step.AgentKey != "owner"
}

// planStepAt is the plan row of the step of w's task at place, ok false where place is no step
// the task holds (the retro, the merge, no act).
func (w Walk) planStepAt(place record.TaskPlace) (record.PlanStep, bool) {
	if place.Kind != record.PlaceStep || place.Position < 1 || place.Position > len(w.Steps) {
		return record.PlanStep{}, false
	}
	return w.Steps[place.Position-1], true
}

// RoleAt is the role that works the step of w's task at place: for a step, the worker of the
// phase its role runs as (phase.RoleFor of plan.RunsAs), which is the role itself for every role
// but acceptance, and the role itself where it runs as step, a role the deployment defines; for a
// step of the role acceptance, the architect where the agent there is the owner (OwnerAt), who
// signs it off, and the role acceptance where it is any other agent, the fresh agent of
// acceptance; at the retro the role of the agent that does it (record.PlaceWorker: the role of the
// task's last step of the type implementation, else the implementer, on whose row the owner's
// retro is recorded); the merger at the merge; and "" at no act or at a place the task does not
// hold. On a task whose roles are Legion's own and whose acceptance is the owner's it answers
// phase.RoleFor of the phase the place derives.
func (w Walk) RoleAt(place record.TaskPlace) claim.Role {
	if place.Kind == record.PlaceMerge {
		return phase.RoleFor(phase.Merging)
	}
	worker, ok := w.workerAt(place)
	if !ok || place.Kind == record.PlaceRetro {
		return worker.Role
	}
	runs := plan.RunsAs(string(worker.Role))
	if runs == phase.Step || (runs == phase.Accepting && !w.OwnerAt(place)) {
		return worker.Role
	}
	return phase.RoleFor(runs)
}

// endingRole is the role whose step a move of w's task out of from ends, read on the walk before
// the move: on a task with plan rows the role of the step at the task's place (RoleAt), which names
// a role the deployment or the plan defines at step, and on an issue with none the role of the phase.
func (w Walk) endingRole(from phase.Phase) claim.Role {
	if w.Stored {
		return w.RoleAt(w.Place)
	}
	return phase.RoleFor(from)
}

// keyedAgent says whether agent, the name a claim of w's issue ends in (claim.Token.Cut), is the
// agent of a key, whose later steps run in its claim and its session. It reads the plan alone: a
// step of the task whose agent has that name (record.PlanStep.AgentName) carries a key, on any
// step of that agent, the first among them included, whose role is the agent's name
// (record.NameAgents). The key owner's steps are the tree's architect's and name no agent of the
// issue. A run with no plan rows walks todaysSteps, whose one key is the owner's, so no claim of
// it is a keyed agent's.
func (w Walk) keyedAgent(agent claim.Agent) bool {
	return slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool {
		return step.AgentKey != "" && step.AgentName() == agent
	})
}

// backwardPlace is the place a move back of w's task to the phase to reaches, ok false where none
// serves it: for a walk with no plan rows the place of to on today's line, whose phases each stand
// once (PlaceOf); for a stored walk the place before w.Place whose step, retro or merge runs as to,
// the nearest of them where a role that stands at two steps runs to at two places before w.Place.
// A failed step's work does not go to the nearest: it returns to the first step of the type
// implementation before it (returnTarget). Where no earlier place runs as to, no backward row
// serves the move. Where to is step and two or more places before w.Place run as step, they are
// steps of roles the move does not tell apart, and its third answer is the two of them nearest
// w.Place, the lower first, which the move's refusal names (backwardRefusal); it is nil in every
// other case.
func (w Walk) backwardPlace(to phase.Phase) (record.TaskPlace, bool, []record.TaskPlace) {
	if !w.Stored {
		place, ok := w.PlaceOf(to)
		return place, ok, nil
	}
	var found []record.TaskPlace
	for at, p := range w.Line {
		if place := placeAt(w.Line, at); p == to && place.Rank() < w.Place.Rank() {
			found = append(found, place)
		}
	}
	switch {
	case len(found) >= 2 && to == phase.Step:
		return record.TaskPlace{}, false, found[len(found)-2:]
	case len(found) >= 1:
		return found[len(found)-1], true, nil
	}
	return record.TaskPlace{}, false, nil
}

// table is the table of w's line: Table for a run with no plan rows, which is TableOf(phase.Order)
// built once, and the table of the task's line with its places otherwise (StoredTableOf).
func (w Walk) table() []Row {
	if !w.Stored {
		return Table
	}
	return StoredTableOf(w.Line)
}
