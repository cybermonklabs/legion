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
	Stored            bool
	Task              string
	ID                record.TaskID
	Branch            string
	Text              string
	Steps             []record.PlanStep
	Needs             []string
	Line              []phase.Phase
	Merges            bool
	RetroBesideMerge  bool
	State             record.TaskState
	Place             record.TaskPlace
	StoppedReason     string
	HoldReason        record.HoldReason
	HoldOriginUnknown bool
	Wait              record.StepWait
	WaitSince         *time.Time
	JoinAttempt       int
	Version           record.PlanVersion
	TaskAttestations  bool
	Roles             []record.PlanRole
}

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

func readWalks(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue) ([]Walk, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return walksOf(issue.Key, stored), nil
}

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

func walkOfTask(key string, stored *record.StoredPlan, task record.PlanTask, merging string) Walk {
	w := Walk{Stored: true, Task: task.Task, ID: task.ID, Branch: task.BranchOf(key), Text: task.BlockText, Steps: stored.Steps[task.Task], Needs: task.Needs,
		Merges: task.Task == merging, State: task.State, Place: task.Place, StoppedReason: task.StoppedReason,
		HoldReason: task.HoldReason, HoldOriginUnknown: task.HoldOriginUnknown, Wait: task.StepWait, WaitSince: task.StepWaitSince,
		JoinAttempt: task.JoinAttempt, Version: stored.Version, TaskAttestations: stored.TaskAttestations, Roles: stored.Roles}
	w.walkLine(stored.RetroBesideMerge)
	return w
}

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

func (w Walk) placeIn(p phase.Phase) (record.TaskPlace, bool) {
	if !w.Stored || w.Place.Kind == "" {
		return w.PlaceOf(p)
	}
	if record.PhaseAt(w.Line, w.Place, record.TaskRunning) != p {
		return record.TaskPlace{}, false
	}
	return w.Place, true
}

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

func (w Walk) storedTask() string {
	if w.Stored {
		return w.Task
	}
	return ""
}

func (w Walk) runPlace(role claim.Role) (record.StepPlace, bool) {
	if at := w.joinedPlace(role); at > 0 {
		return (record.TaskPlace{Kind: record.PlaceStep, Position: at}).StepPlace(w.Task), true
	}
	return record.RunPlaceAt(role, w.storedTask(), w.Place, w.Steps, w.Merges, w.placePhase())
}

func (w Walk) planTask() record.PlanTask {
	return record.PlanTask{ID: w.ID, Task: w.Task, State: w.State, Place: w.Place, HoldReason: w.HoldReason, HoldOriginUnknown: w.HoldOriginUnknown}
}

func (w Walk) stepAt(place record.TaskPlace) (record.PlanStep, bool) {
	if !w.Stored {
		return record.PlanStep{}, false
	}
	return record.StepOfPlace(w.Steps, place)
}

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

func (w Walk) atImplementation(at phase.Phase) bool {
	place, _ := w.placeIn(at)
	step, ok := w.implementationPlace(place)
	return ok && step == place
}

func (w Walk) steps() []phase.Phase {
	return record.LineSteps(w.Line)
}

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

func taskStanding(w Walk) (phase.Phase, *record.Hold) {
	return record.TaskStanding(w.placePhase(), w.State, w.HoldReason, w.HoldOriginUnknown)
}

func (w Walk) placePhase() phase.Phase {
	return record.PhaseAt(w.Line, w.Place, w.State)
}

func (w Walk) workPhase(issue record.Issue) phase.Phase {
	if w.Stored || w.Place.Kind != "" {
		return w.placePhase()
	}
	return issue.Phase
}

func issuePhaseOfTasks(tasks []Walk) (phase.Phase, *record.Hold) {
	at, hold, _ := tasksPhaseBesides(tasks, -1)
	return at, hold
}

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

func heldForVerifying(w Walk) bool {
	return w.State == record.TaskRunning && w.Wait == record.StepWaitVerifying
}

func heldForVerifyingAsPassed(tasks []Walk) []Walk {
	if !slices.ContainsFunc(tasks, heldForVerifying) {
		return tasks
	}
	read := slices.Clone(tasks)
	for i := range read {
		if heldForVerifying(read[i]) {
			read[i].State = record.TaskPassed
		}
	}
	return read
}

func orderRank(p phase.Phase) int {
	if p == phase.Step {
		p = phase.Implementing
	}
	return slices.Index(phase.Order, p) + 1
}

func (w Walk) implementationStart() record.TaskPlace {
	for i, step := range w.Steps {
		if step.Type == plan.TypeImplementation {
			return record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
		}
	}
	return record.TaskPlace{}
}

func (w Walk) implements(role claim.Role) bool {
	return slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool {
		return step.Type == plan.TypeImplementation && claim.Role(step.Role) == role
	})
}

func mergeForwardStands(w Walk, place record.TaskPlace) bool {
	return classify.MergeForwardStands(w.implementationStart(), place)
}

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
	if issue.OwnState == record.IssueVerifying && !w.Merges {
		own = record.IssueVerifying
	} else if own != record.IssueStateNone {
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

func (e *Engine) runningAt(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, hold *record.Hold) ([]record.RunningStep, error) {
	return e.store.RunningSteps(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: hold})
}

func joinsNeeds(w Walk, key string) bool {
	return w.Branch != claim.IssueBranch(key) || len(w.Needs) > 0
}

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
// ChildrenWait). The caller's copy of the phase names where it stands in one thing alone: whether
// its change has merged (record.ChangeMerged, the copy in verifying or at done), which decides the
// hold of a plan whose two or more tasks record no needs (record.SinksHold); a caller that
// moves the issue past its merge writes that copy, or its own state, and the write reads it.
func (e *Engine) WriteIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := e.writeIssue(ctx, tx, issue)
	return err
}

func (e *Engine) writeIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, error) {
	walks, err := readWalks(ctx, e.store, tx, issue)
	if err != nil {
		return record.Issue{}, err
	}
	at, hold := derivedStanding(issue, walks)
	return e.putStanding(ctx, tx, issue, at, hold)
}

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

func returnsWork(trigger TriggerKind) bool {
	return trigger == TriggerTesterFailed || trigger == TriggerReviewRejected || trigger == TriggerStepFailed
}

func failsIn(p phase.Phase, trigger TriggerKind) bool {
	for _, step := range stepRows {
		if step.from == p && step.trigger == trigger && step.to != "" {
			return true
		}
	}
	return false
}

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

func (w Walk) returnsUnnamed(from phase.Phase, trigger TriggerKind, target record.TaskPlace) bool {
	return w.Stored && returnsWork(trigger) && target == (record.TaskPlace{}) && failsIn(from, trigger)
}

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

func returnStep(issue record.Issue, w Walk, from stepSite, n int) (record.TaskPlace, string) {
	if !w.Stored {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and %s has no plan of tasks in Legion's record, so it has no step to name; send the move again without returnTo; nothing was recorded",
			n, issue.Key)
	}
	at, ok := w.resolveSite(from)
	step := at.Kind == record.PlaceStep && at.Position >= 1 && at.Position <= len(w.Steps)
	if !ok || !step && at.Kind != record.PlaceRetro && at.Kind != record.PlaceMerge {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has no step that runs as %s now (its steps are %s), so this move names no step of the task to return to; send the move again without returnTo; nothing was recorded",
			n, w.Task, issue.Key, from.at, strings.Join(plan.Words(record.NamedSteps(w.Steps)), " "))
	}
	sent := at.Kind
	if step {
		sent = fmt.Sprintf("step %d (%s)", at.Position, w.Steps[at.Position-1].Role)
	}
	named := record.TaskPlace{Kind: record.PlaceStep, Position: n}
	switch {
	case n > len(w.Steps):
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s has steps 1 to %d, so it names no step of the task whose %s moves back; send the move again naming an earlier step of that task, or without returnTo; nothing was recorded",
			n, w.Task, issue.Key, len(w.Steps), sent)
	case named.Rank() >= at.Rank():
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and step %d (%s) of task %s of %s is not before %s, the step that moves back; send the move again naming an earlier step, or without returnTo; nothing was recorded",
			n, n, w.Steps[n-1].Role, w.Task, issue.Key, sent)
	}
	return named, ""
}

func (w Walk) table() []Row {
	if !w.Stored {
		return Table
	}
	return joinedTable(w.Line, w.Steps)
}

func (w Walk) lostAt(place record.TaskPlace, d plan.Deployment) (record.TaskPlace, bool) {
	if _, _, lost := w.lostWork(place, d); !lost {
		return record.TaskPlace{}, false
	}
	return place, true
}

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

func (w Walk) planRole(name string) *plan.PlanRole {
	i := slices.IndexFunc(w.Roles, func(role record.PlanRole) bool { return role.Role == name })
	if i < 0 {
		return nil
	}
	defined := w.Roles[i].PlanRole()
	return &defined
}

func (w Walk) deployment(d plan.Deployment) plan.Deployment {
	return planDeployment(record.PlanRoles(w.Roles), d)
}

func planDeployment(roles []plan.PlanRole, d plan.Deployment) plan.Deployment {
	if len(roles) == 0 {
		return d
	}
	d.Roles = plan.RolesOf(plan.Plan{Roles: roles}, d)
	return d
}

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

func (w Walk) lostFrom(first int, d plan.Deployment) (record.TaskPlace, bool) {
	for n := first; n <= len(w.Steps); n++ {
		if lost, ok := w.lostAt(record.TaskPlace{Kind: record.PlaceStep, Position: n}, d); ok {
			return lost, true
		}
	}
	return record.TaskPlace{}, false
}
