package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TaskScope is one task of an issue's run that a step handler acts on, read once in the handler's
// transaction: the issue as the record holds it, the task's walk, and the plan both were read
// from. The issue is never rewritten for the task: where the task stands is its walk's, its place,
// its state and its hold reason, with the issue's own states kept over it (standing), and the
// issue's phase is the copy the one writer keeps for Dispatch (putStanding), which no reader of
// the task's standing reads. For a run with plan rows the walk is its task's (scopeOn), whatever
// the plan's count of tasks; a run with no plan rows is its issue itself, walking today's line
// (noPlanScope). Every function that starts, moves, holds, stops or restarts a step takes one, and
// its fields are unexported, so no package but workflow can make or change a scope: a bare
// record.Issue reaches no step, and the one place a run with no plan rows becomes a scope is
// noPlanScope. join is the phase the task stands at where the scope is the view of a later step
// of the join at the task's place (stepView), whose walk stands at that step's own place; "" for
// every other scope.
type TaskScope struct {
	issue  record.Issue
	walk   Walk
	plan   *record.StoredPlan
	taskID record.TaskID
	run    record.StepRef
	join   phase.Phase
}

// standing is where s's task stands: for a run with plan rows the phase and the hold its walk's
// place, state and hold reason give, with the issue's own states kept over them
// (record.StandingOfTask); for a run with no plan rows, which holds no task row, where the issue's
// own states put it (derivedStanding over today's walk). It reads neither the phase nor the hold
// the record keeps as Dispatch's copy (issues.phase, held_from, hold_reason), so a copy left stale
// moves no reader of the task.
func (s TaskScope) standing() (phase.Phase, *record.Hold) {
	if !s.walk.Stored {
		return derivedStanding(s.issue, []Walk{s.walk})
	}
	return record.StandingOfTask(s.issue, s.walk.planTask(), s.walk.Line)
}

// at is the phase s's task stands in (standing).
func (s TaskScope) at() phase.Phase {
	at, _ := s.standing()
	return at
}

// hold is the hold s's task stands in (standing), nil where it is not held.
func (s TaskScope) hold() *record.Hold {
	_, hold := s.standing()
	return hold
}

// standsAt is the phase of the step s's task stands at (record.StandsAtOf over its standing): the
// phase its hold is from while it is held, its retro for a parent held for its children, and its
// phase otherwise.
func (s TaskScope) standsAt() phase.Phase {
	return record.StandsAtOf(s.standing())
}

// placedAt is the phase of the place s's task stands at (record.PlacedAtOf over its standing): the
// phase its hold is from while it is held, and its phase otherwise.
func (s TaskScope) placedAt() phase.Phase {
	return record.PlacedAtOf(s.standing())
}

// heldFor says whether s's task stands held for reason.
func (s TaskScope) heldFor(reason record.HoldReason) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, reason)
}

// workPhase is the phase the worker of s's task works where the task stands (Walk.workPhase): the
// phase of its place on its walk, which a start of its step is stamped with and its task names,
// whatever wait or hold the issue's own states lay over the task (standing).
func (s TaskScope) workPhase() phase.Phase {
	return s.walk.workPhase(s.issue)
}

// reviewerRunsAt says whether the reviewer's step of this task runs at p. At a join, the task's
// own plan row determines whether the reviewer has reported or waits; this does not depend on the
// aggregate issue phase. Outside a join, the task's running-step rows determine the answer.
func (s TaskScope) reviewerRunsAt(p phase.Phase) bool {
	if joined := s.walk.joinedPlace(claim.RoleReviewer); joined > 0 {
		if p != s.walk.placePhase() || s.at() != p || s.walk.State != record.TaskRunning ||
			s.walk.Wait != record.StepWaitNone || s.plan == nil {
			return false
		}
		task, ok := s.plan.TaskOf(s.walk.Task)
		return ok && !slices.Contains(task.JoinReported, joined)
	}
	return slices.ContainsFunc(s.issue.Running, func(step record.RunningStep) bool {
		return step.Task == s.walk.Task && step.Phase == p && step.Role == claim.RoleReviewer
	})
}

// joinsReview says whether s's task stands at a join that holds the reviewer's step
// (Walk.joinedPlace) while it stands at p, a phase of a step (standsAtStep), whether that step
// runs, waits for its agent or has reported.
func (s TaskScope) joinsReview(p phase.Phase) bool {
	return standsAtStep(p) && s.walk.joinedPlace(claim.RoleReviewer) > 0
}

// standsAtStep says whether p is a phase a task stands at a step in: today's phases and step, and
// none of admitted, awaiting_person, awaiting_children, held, verifying and done.
func standsAtStep(p phase.Phase) bool {
	return p == phase.Step || slices.Contains(phase.Order, p)
}

// reviewOpen says whether s's task stands where its reviewer's step runs (record.Issue.ReviewOpen,
// read on the task's standing, TaskScope.at): in reviewing, the phase the reviewer runs as, or at a
// join whose reviewer's step runs (reviewerRunsAt). A held task's reviewer runs neither way: the
// hold stops its step until the retry restores it. The readers of the reviewer's own work read it;
// whether the round itself is open, at every join that holds the reviewer's step, is
// reviewRoundOpen.
func (s TaskScope) reviewOpen() bool {
	at := s.at()
	return at == phase.Reviewing || s.reviewerRunsAt(at)
}

// reviewRoundOpen says whether the review round of s's task is open (record.Issue.ReviewRoundOpen,
// read on the task's standing): reviewOpen, or, for a task that is not held and stands at a step, a
// join of its task that holds the reviewer's step (joinsReview), whether that step runs, waits for
// its agent or has reported. The readers that decide, wait on or re-ask the round read it here, so
// the engine and the state agree on the round of a join whatever its reviewer's step is doing.
func (s TaskScope) reviewRoundOpen() bool {
	at, hold := s.standing()
	return at == phase.Reviewing || s.reviewerRunsAt(at) || hold == nil && s.joinsReview(at)
}

// reviewRoundStands is reviewRoundOpen read where s's task stands (standsAt), as
// record.Issue.ReviewRoundStands reads it: a hold from reviewing, from a join whose review step ran,
// or from a join that holds the reviewer's step, counts as standing there, so the round a retry puts
// back keeps the decision a review gave it during the hold.
func (s TaskScope) reviewRoundStands() bool {
	at := s.standsAt()
	return at == phase.Reviewing || s.reviewerRunsAt(at) || s.joinsReview(at)
}

// roundAt is the phase the review round of s's task is judged at (reviewRound): reviewing where the
// round is open (reviewRoundOpen), at a join that holds the reviewer's step among them, and the
// phase the task stands at otherwise, where no round is judged.
func (s TaskScope) roundAt() phase.Phase {
	if s.reviewRoundOpen() {
		return phase.Reviewing
	}
	return s.at()
}

// running is the running steps a fresh read of s's issue gives where s's task stands, its hold with
// it (runningAt over standing), read in tx.
func (e *Engine) running(ctx context.Context, tx pgx.Tx, s TaskScope) ([]record.RunningStep, error) {
	at, hold := s.standing()
	running, err := e.runningAt(ctx, tx, s.issue, at, hold)
	if err != nil || len(running) == 0 {
		return running, err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return nil, err
	}
	for i := range running {
		if run, open := record.RunOfStep(runs, s.issue.Key, running[i]); open {
			running[i].Role = run.Role
			running[i].RunsAsAgent = tokenAgent(run.Claim)
			if current, ok := run.Phase(); ok {
				running[i].Phase = current
			}
		}
	}
	return running, nil
}

// workingRoles is the role of each step that works s's issue at p (record.WorkingRoles, over s's
// standing): each running step there, held or not (record.Issue.RolesAt), and, where s's task
// stands stopped at p, the step its stop ended (record.Store.StoppedStep of s's task, read in tx on
// store), since a stopped task's step is no running step: a late report of it, its claim's failure,
// an operator's retry of it and a CI settlement each meet that stop rather than a phase another
// role works.
func workingRoles(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope, p phase.Phase) ([]claim.Role, error) {
	roles := s.issue.RolesAt(p)
	at, hold := s.standing()
	if record.StandsAtOf(at, hold) != p || !record.HeldForOf(at, hold, record.HoldTaskStopped) {
		return roles, nil
	}
	stopped, ok, err := store.StoppedStep(ctx, tx, s.issue, s.walk.Task)
	if err != nil || !ok {
		return roles, err
	}
	return append(roles, stopped.Role), nil
}

// worksAt says whether role works a step of s's issue at p (workingRoles).
func (e *Engine) worksAt(ctx context.Context, tx pgx.Tx, s TaskScope, p phase.Phase, role claim.Role) (bool, error) {
	roles, err := workingRoles(ctx, e.store, tx, s, p)
	return slices.Contains(roles, role), err
}

// heldAsWritten says whether written, the issue as the one writer wrote it (putStanding, which
// answers the copy at the standing the one function computed), stands held: the issue's own hold,
// which dates the hold's beginning (holdBegan), not a hold of one of its tasks while another runs.
func heldAsWritten(written record.Issue) bool {
	return written.Phase == phase.Held && written.Hold != nil
}

// Task is the id of s's task: a task of the plan, or defaultTask for a run with no plan rows.
func (s TaskScope) Task() string { return s.walk.Task }

// heldSummary is what a held notice of s's task says of the step it holds, so its owner reads which
// of its tasks is held: `task <id>, step <i>`, or the task's retro or its merge, for every run with
// plan rows, whatever the plan's count of tasks, and "" for a run with none, which has no task to
// name, as the texts about a task's returns read it (taskLabel, taskSentence); arrive's journal
// line names the task by the same rule. A plan of one task reads its workers, entries and pull
// requests as a plan of several does: each belongs to its stored task and run.
func heldSummary(s TaskScope) string {
	w := s.walk
	switch {
	case !w.Stored:
		return ""
	case w.Place.Kind == record.PlaceRetro:
		return fmt.Sprintf("task %s, its retro", w.Task)
	case w.Place.Kind == record.PlaceMerge:
		return fmt.Sprintf("task %s, its merge", w.Task)
	}
	return fmt.Sprintf("task %s, step %d", w.Task, w.Place.Position)
}

// scopeOn is the scope of task of stored, the plan of issue's run, which the caller read and which
// is not nil, whatever its count of tasks (scopeOfTask). False where the plan holds no such task.
func scopeOn(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool) {
	row, ok := stored.TaskOf(task)
	if !ok {
		return TaskScope{}, false
	}
	merging, _ := stored.MergingTask()
	return scopeOfTask(issue, stored, row, merging), true
}

// scopeOfTask is the scope of row, a task of stored, the plan of issue's run, whose task that
// merges is merging (record.StoredPlan.MergingTask), "" for none: the issue as read, and the
// task's walk (walkOfTask), where the task stands (TaskScope.standing).
func scopeOfTask(issue record.Issue, stored *record.StoredPlan, row record.PlanTask, merging string) TaskScope {
	return TaskScope{issue: issue, walk: walkOfTask(issue.Key, stored, row, merging), plan: stored, taskID: row.ID}
}

// noPlanScope is the scope of a run with no plan rows: the issue itself, walking today's line as
// the task default (todaysWalk). It is the one adapter of such a run, which reads no plan: a
// generation not started, one parked at done, and one whose close waits with no plan rows of its
// own. Such a run holds no task row, so it stands where the issue's own states put it
// (TaskScope.standing): no step of it can run.
func noPlanScope(issue record.Issue) TaskScope {
	return TaskScope{issue: issue, walk: todaysWalk()}
}

// attachRun keeps the open run at the scope's task and place. A retro beside the merge is
// another run of the same task, so the place matters as well as the task identity.
func (s *TaskScope) attachRun(runs []record.Run) {
	s.run = record.StepRef{}
	for _, run := range runs {
		if run.Mark == record.RunOpen && run.Ref.Task() == s.taskID &&
			run.Ref.Place() == s.walk.Place.StepPlace(s.walk.Task) {
			s.run = run.Ref
			return
		}
	}
}

// scopeWithRun attaches the stored open run to a scope built from plan rows.
func scopeWithRun(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope) (TaskScope, error) {
	if s.taskID.String() == "" {
		s.run = record.StepRef{}
		return s, nil
	}
	runs, err := store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err == nil {
		s.attachRun(runs)
	}
	return s, err
}

// scopeWithRunResult preserves a scope builder's error and attaches its run only on success.
func scopeWithRunResult(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope, err error) (TaskScope, error) {
	if err != nil {
		return s, err
	}
	return scopeWithRun(ctx, store, tx, s)
}

// scopesOn is the scope of each task of stored, the plan of issue's run, in task id order
// (scopeOfTask, on the task that merges read once, as walksOf reads it), and the one scope
// noPlanScope makes where stored is nil.
func scopesOn(issue record.Issue, stored *record.StoredPlan) []TaskScope {
	if stored == nil {
		return []TaskScope{noPlanScope(issue)}
	}
	merging, _ := stored.MergingTask()
	scopes := make([]TaskScope, len(stored.Tasks))
	for at, row := range stored.Tasks {
		scopes[at] = scopeOfTask(issue, stored, row, merging)
	}
	return scopes
}

// scopeOrNoPlan is the scope of task of stored, the plan of issue's run at the generation issue
// names, which the caller read: noPlanScope where stored is nil, whatever task is named; false
// where the plan holds no such task (scopeOn).
func scopeOrNoPlan(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool) {
	if stored == nil {
		return noPlanScope(issue), true
	}
	return scopeOn(issue, stored, task)
}

// scopeOf is the scope of task of issue's run, read in tx (scopeOrNoPlan), for a task the caller
// holds from the plan (a task of a fact, a stopped task): noPlanScope for a run with no plan rows,
// whatever task is named; a task the plan does not hold is an error.
func (e *Engine) scopeOf(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	s, ok := scopeOrNoPlan(issue, stored, task)
	if !ok {
		return s, fmt.Errorf("read %s at generation %d for task %s: its plan holds no such task", issue.Key, issue.Generation, task)
	}
	return scopeWithRun(ctx, e.store, tx, s)
}

// scopes is the scope of each task of issue's run, in task id order, read in tx (scopesOn): a
// reader that reads every step of the issue reads each of them.
func (e *Engine) scopes(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	scopes := scopesOn(issue, stored)
	if stored == nil {
		return scopes, nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	for at := range scopes {
		scopes[at].attachRun(runs)
	}
	return scopes, nil
}

// mergingScope is the scope of the task of issue's plan whose work is the issue's that merges
// (record.StoredPlan.MergingTask), read in tx: the task a fact that names no task of its own and
// reaches none by its claim or its branch acts on, and the one whose retro, merge and pull request
// are the issue's own (record.Store.MergePullRequest), whatever the plan's count of tasks. A run
// with no plan rows is its issue (noPlanScope). A plan with no task that merges is an error.
func (e *Engine) mergingScope(ctx context.Context, tx pgx.Tx, issue record.Issue) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	s, err := mergingScopeOn(issue, stored)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

// mergingScopeOn is mergingScope on stored, the plan of issue's run, which the caller read and
// which is not nil.
func mergingScopeOn(issue record.Issue, stored *record.StoredPlan) (TaskScope, error) {
	task, ok := stored.MergingTask()
	if !ok {
		return TaskScope{}, fmt.Errorf("read %s at generation %d: its plan of %d tasks holds no one task that merges", issue.Key, issue.Generation, len(stored.Tasks))
	}
	if s, on := scopeOn(issue, stored, task); on {
		return s, nil
	}
	return TaskScope{}, fmt.Errorf("read %s at generation %d: its plan of %d tasks holds no one task that merges", issue.Key, issue.Generation, len(stored.Tasks))
}

// standingScope is the scope of the task of issue's run whose standing is the issue's computed
// phase, the first in task id order, else the task that merges (mergingScopeOn), read in tx: the
// scope a reader of the step issue itself stands in reads where nothing names a task, as the
// admission pass's stop of a parent for its children (StopForChildren) and the return out of
// awaiting_children (ReturnFromChildren) do, and the line a reader outside the engine names
// (LineOf). A run with no plan rows is its issue (noPlanScope).
func (e *Engine) standingScope(ctx context.Context, tx pgx.Tx, issue record.Issue) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	s, err := standingScopeOn(issue, stored)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

// standingScopeOn is standingScope on stored, the plan of issue's run, which the caller read: the
// first task that stands where the one function puts the issue (derivedStanding over the walks of
// stored), else the task that merges; noPlanScope where stored is nil. It reads no
// copy of the issue's phase.
func standingScopeOn(issue record.Issue, stored *record.StoredPlan) (TaskScope, error) {
	if stored == nil {
		return noPlanScope(issue), nil
	}
	walks := walksOf(issue.Key, stored)
	at, _ := derivedStanding(issue, walks)
	for i, w := range walks {
		s := TaskScope{issue: issue, walk: w, plan: stored, taskID: stored.Tasks[i].ID}
		if s.at() == at {
			return s, nil
		}
	}
	return mergingScopeOn(issue, stored)
}

// pullRequestScope is the scope a fact of pr, a pull request of issue, is read on, from the plan
// of issue's run at its generation as store holds it in tx: the task whose branch pr is on
// (pullRequestScopeOn), whatever task its row was recorded under, so a fact of one task's pull
// request moves that task and no other, and one of a done or left task's moves none, its standing
// being done; else the task that merges (mergingScopeOn), whose pull request is the issue's
// own where no one task holds the branch. A run with no plan rows is its issue, whatever branch
// the pull request is on. Every handler of a fact of a pull request reads its task here, never the
// phase the issue's tasks derive: the opened (pullRequestOpened, on the plan it read,
// pullRequestScopeIn), and through issueOfPullRequest the synchronize, the push, the merge state's
// read and its failed read, the review, the merge and the close.
func pullRequestScope(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (TaskScope, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return noPlanScope(issue), err
	}
	s, err := pullRequestScopeIn(issue, stored, pr)
	return scopeWithRunResult(ctx, store, tx, s, err)
}

// pullRequestScopeIn is pullRequestScope on stored, the plan of issue's run, which the caller read:
// noPlanScope where stored is nil.
func pullRequestScopeIn(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) (TaskScope, error) {
	if stored == nil {
		return noPlanScope(issue), nil
	}
	if s, ok := pullRequestScopeOn(issue, stored, pr); ok {
		return s, nil
	}
	return mergingScopeOn(issue, stored)
}

// pullRequestScopeOn is the scope of the task of stored, the plan of issue's run, which the caller
// read and which is not nil, whose branch pr is on in the issue's repository
// (record.StoredPlan.TaskOfBranch, the rule every read of a pull request's task reads by,
// record.PullRequest.Task). False where no one task of stored holds the branch, and for a pull
// request of another repository (scopeOn).
func pullRequestScopeOn(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) (TaskScope, bool) {
	task, ok := stored.TaskOfBranch(issue, pr.Repo, pr.Branch)
	if !ok {
		return TaskScope{}, false
	}
	return scopeOn(issue, stored, task)
}

// issueOfPullRequest is the issue pr is recorded for, read through the engine's store on pr's
// scope (pullRequestIssueScope, pullRequestScope): what each handler of a fact of the pull request
// acts on. ok is false where the record holds no such issue.
func (e *Engine) issueOfPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (TaskScope, bool, error) {
	return pullRequestIssueScope(ctx, e.store, tx, pr)
}

// StandingOfPullRequest is the phase and hold of pr's task (TaskScope.standing), whether the
// reviewer's step of that task runs at that phase (TaskScope.reviewerRunsAt: at a join whose
// reviewer's step runs, as tester+reviewer's in testing), and the line of phases that task walks
// (Walk.Line), as store holds them in tx. They come from the scope each handler of a fact of the
// pull request acts on (issueOfPullRequest), never from the issue's aggregate phase copy. A run
// with no plan rows uses its own states and today's line. ok is false where the record holds no
// such issue. The daemon uses this standing to decide whether a read of a conflicting head needs
// its checks too (classify.ConflictReadsHeadChecks), on the same task the workflow decides the
// confirmed conflict on (mergeability).
func StandingOfPullRequest(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (phase.Phase, *record.Hold, bool, []phase.Phase, bool, error) {
	s, ok, err := pullRequestIssueScope(ctx, store, tx, pr)
	if err != nil || !ok {
		return "", nil, false, nil, false, err
	}
	at, hold := s.standing()
	return at, hold, s.reviewerRunsAt(at), s.walk.Line, true, nil
}

// pullRequestIssueScope is the scope of the issue pr is recorded for, read through store in tx on
// pr's scope (pullRequestScope), the one body of issueOfPullRequest and StandingOfPullRequest. ok
// is false where the record holds no such issue.
func pullRequestIssueScope(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (TaskScope, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return TaskScope{}, false, err
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, pr)
	return s, err == nil, err
}

// settlementReach resolves the task whose branch pr holds, with its running steps, for
// tellChecks and settlementWakeRoles. selected is true where that task exists; callers read its
// standing from the returned scope and never rewrite the issue's aggregate standing. Otherwise
// the settlement reaches the whole issue and its running steps, as a task-empty pull request or
// a branch no one task holds does. A task-empty pull request needs no plan read.
func (e *Engine) settlementReach(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (scope TaskScope, steps []record.RunningStep, selected bool, err error) {
	if pr.Task == "" {
		return scope, issue.Running, false, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return scope, issue.Running, false, err
	}
	return e.settlementReachOn(ctx, tx, issue, pr, stored)
}

// settlementReachOn reuses the plan a caller also needs to select the implementation worker.
func (e *Engine) settlementReachOn(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest, stored *record.StoredPlan) (scope TaskScope, steps []record.RunningStep, selected bool, err error) {
	if pr.Task == "" || stored == nil {
		return scope, issue.Running, false, nil
	}
	scope, selected = pullRequestScopeOn(issue, stored, pr)
	if !selected {
		return scope, issue.Running, false, nil
	}
	steps, err = e.running(ctx, tx, scope)
	if err != nil {
		return scope, nil, true, err
	}
	// RunningSteps returned this slice for this read; filtering it in place leaves the issue's
	// aggregate Running untouched.
	steps = slices.DeleteFunc(steps, func(step record.RunningStep) bool { return step.Task != scope.walk.Task })
	return scope, steps, true, nil
}

// ScopeOfStep reads the scope of step for admission's send of a phase worker's owed entry
// (resumeSlottedWorkers, sendPhaseEntry), using its run's plan rows in tx. Its shared builder
// (scopeOfStepOn) also serves the silence repair (phaseWorkerRecord), the boot's resume
// (suspendedPhaseOwners), and the ready of a claim (readyWorkerTask) on plans each reads once:
// the resume for each running step of the issue it resumes, and the ready for the ask and
// the hold too (claimReady).
func (e *Engine) ScopeOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	s, err := scopeOfStepOn(issue, stored, step)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

// scopeOfStepOn is Engine.ScopeOfStep on stored, the plan of issue's run, which the caller read:
// the scope of step's task (scopeOrNoPlan). Its standing comes from TaskScope.standing, while its
// issue remains the stored aggregate. The task's walk and the resume composed on it (ResumeTask)
// are that task's; for a run with no plan rows the scope uses the issue's own states. What the
// reader queues for the step names the step's phase, so two steps of one issue at two phases are
// two starts rather than one start of the issue's phase.
func scopeOfStepOn(issue record.Issue, stored *record.StoredPlan, step record.RunningStep) (TaskScope, error) {
	s, ok := scopeOrNoPlan(issue, stored, step.Task)
	if !ok {
		return TaskScope{}, fmt.Errorf("read %s at generation %d for the step of task %s: its plan holds no such task", issue.Key, issue.Generation, step.Task)
	}
	return s.of(step.Role), nil
}

// scopeOfRole selects a stored run by its claim and role, then its canonical task scope.
func (e *Engine) scopeOfRole(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, named claim.Token) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	var runs []record.Run
	runsRead := false
	finish := func(s TaskScope, err error) (TaskScope, error) {
		if err != nil {
			return s, err
		}
		if runsRead {
			s.attachRun(runs)
			return s, nil
		}
		return scopeWithRun(ctx, e.store, tx, s)
	}
	if token := factClaim(issue, role, named); token != "" {
		if runs, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
			return TaskScope{}, err
		}
		runsRead = true
		for _, run := range runs {
			if run.Claim == token && run.Role == role {
				return finish(scopeOrStanding(issue, stored, run.Ref.Task().String()))
			}
		}
	}
	if step, ok := openStepIn(issue.Running, role); ok {
		return finish(scopeOrStanding(issue, stored, step.Task))
	}
	if s, ok := heldOrStoppedOf(issue, stored, role); ok {
		return finish(s, nil)
	}
	return finish(standingScopeOn(issue, stored))
}

// heldOrStoppedOf is the scope of the held or stopped task of stored, the plan of issue's run, whose
// step at its place is role's (Walk.endingRole), first in task id order: a stopped task's step is no
// running step, so a fact of role reaches it here (scopeOfRole, completionScope). ok is false
// where no such task stands.
func heldOrStoppedOf(issue record.Issue, stored *record.StoredPlan, role claim.Role) (TaskScope, bool) {
	for _, s := range scopesOn(issue, stored) {
		if (s.walk.State == record.TaskHeld || s.walk.State == record.TaskStopped) && s.walk.endingRole(s.standsAt()) == role {
			return s, true
		}
	}
	return TaskScope{}, false
}

// scopeOrStanding is the scope of task of stored, the plan of issue's run, which the caller read
// and which is not nil (scopeOn), else, where the plan holds no such task, the scope of the task
// that stands where issue stands (standingScopeOn).
func scopeOrStanding(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, error) {
	if s, ok := scopeOn(issue, stored, task); ok {
		return s, nil
	}
	return standingScopeOn(issue, stored)
}

// tokenAgent is the agent whose claim token is token (claim.Token.Cut), "" for a token that names
// none.
func tokenAgent(token claim.Token) claim.Agent {
	_, agent, _ := token.Cut()
	return agent
}

// factClaim is the claim a fact of role's claim token is of on issue, as a run names it
// (record.Run.Claim): token where it names an agent (tokenAgent), and role's own token
// (claim.NewToken) where it names none, a fact built without its claim; none where issue names no
// claims (recordsSteps) or role is no role, which claim.NewToken refuses.
func factClaim(issue record.Issue, role claim.Role, token claim.Token) claim.Token {
	if tokenAgent(token) != "" {
		return token
	}
	if !recordsSteps(issue) {
		return ""
	}
	own, err := stepClaim(issue, issue.Key, role)
	if err != nil {
		return ""
	}
	return own
}

// claimRunTask is the task of the run of issue that token runs (record.Store.RunOfClaim): its open
// run at the issue's generation, else, for a report that comes after its run ended, its latest run
// there; and whether token runs one. A fact a claim reports names the claim and not its run, and is
// of that run's task. No token runs none.
func claimRunTask(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, token claim.Token) (string, bool, error) {
	run, ran, err := claimRun(ctx, store, tx, issue, token)
	if err != nil || !ran {
		return "", false, err
	}
	return run.Ref.Task().String(), true, nil
}

// claimRun discovers the claim's stored run, preserving RunOfClaim's open/latest fallback.
// An absent token or an absent run names no run.
func claimRun(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, token claim.Token) (record.Run, bool, error) {
	if token == "" {
		return record.Run{}, false, nil
	}
	run, ran, err := store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
	if err != nil || !ran {
		return record.Run{}, false, err
	}
	return run, true, nil
}

// completionScope is the scope a completion (fact, intake.HandoffComplete) is read on: the task the
// route named (fact.Task); for a fact that names none, the task of the run the claim runs
// (claimRunTask: its open run at the issue's generation, else its latest run there, a completion of
// a run that ended), else the held or stopped task whose step at its place is the role's
// (heldOrStoppedOf: the report of the run a stop ended), the claim read as factClaim reads it. A
// completion of the role's own claim (claim.NewToken) that none of them reaches is of the plan's
// merging task: the claim of a row raised before the plan, or of a step a later version took off
// the task's line. A keyed agent's claim that none of them reaches runs no step of the plan, and ok
// is false: the completion is of no step, and moves no task. A run with no plan rows is its issue.
// A record key that is no issue key names no claim and keeps no run (recordsSteps, factClaim's ""),
// so a completion there that names no task is of the running step its role works (Issue.Running).
func (e *Engine) completionScope(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.HandoffComplete) (TaskScope, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err == nil, err
	}
	task := fact.Task
	token := factClaim(issue, fact.Role, fact.Claim)
	if task == "" {
		if task, _, err = claimRunTask(ctx, e.store, tx, issue, token); err != nil {
			return TaskScope{}, false, err
		}
	}
	if task == "" && token == "" {
		if step, ok := openStepIn(issue.Running, fact.Role); ok {
			task = step.Task
		}
	}
	if task == "" && token != "" {
		if s, ok := heldOrStoppedOf(issue, stored, fact.Role); ok {
			s, err := scopeWithRun(ctx, e.store, tx, s)
			return s, err == nil, err
		}
		if own, err := stepClaim(issue, issue.Key, fact.Role); err == nil && token == own {
			task, _ = stored.MergingTask()
		}
	}
	s, ok := scopeOn(issue, stored, task)
	if !ok {
		return s, false, nil
	}
	s, err = scopeWithRun(ctx, e.store, tx, s)
	return s, err == nil, err
}

// actScope is the scope an owner's call on the act at answers is read on (sign_off and the
// architect's move back, at accepting): the task the call names, or, where it names none, the one
// task that stands at at (TaskScope.at). A named task that does not stand at at is refused
// (intake.TaskNotAtPhase), and so is a call that names none while two or more tasks stand there
// (intake.TaskRequired). With none there ok is false: the issue stands at another act, and each
// call refuses it with the issue's own phase. A run with no plan rows is its issue, which holds no
// task: a call that names one is refused (intake.TaskOfNoPlan), and one that names none stands at
// at only where the issue's own states put it there. stored is the plan of issue's run at its
// generation, as the caller read it.
func (e *Engine) actScope(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string, at phase.Phase) (TaskScope, bool, *intake.Refusal, error) {
	switch {
	case stored == nil && task != "":
		return TaskScope{}, false, intake.TaskOfNoPlan(issue.Key, task), nil
	case stored == nil:
		s := noPlanScope(issue)
		return s, s.at() == at, nil, nil
	}
	s, ok, refusal := actScopeWith(issue, stored, task, at)
	if refusal != nil || !ok {
		return s, ok, refusal, nil
	}
	s, err := scopeWithRun(ctx, e.store, tx, s)
	return s, ok, nil, err
}

// actScopeWith is actScope on stored, the plan of issue's run, which the caller read and which is
// not nil.
func actScopeWith(issue record.Issue, stored *record.StoredPlan, task string, at phase.Phase) (TaskScope, bool, *intake.Refusal) {
	if task != "" {
		s, ok := scopeOn(issue, stored, task)
		switch {
		case !ok:
			return TaskScope{}, false, intake.TaskNotAtPhase(issue.Key, task, "", at)
		case s.at() != at:
			return TaskScope{}, false, intake.TaskNotAtPhase(issue.Key, task, s.at(), at)
		}
		return s, true, nil
	}
	var standing []TaskScope
	var ids []string
	for _, s := range scopesOn(issue, stored) {
		if s.at() == at {
			standing, ids = append(standing, s), append(ids, s.walk.Task)
		}
	}
	switch len(standing) {
	case 0:
		return TaskScope{}, false, nil
	case 1:
		return standing[0], true, nil
	}
	return TaskScope{}, false, intake.TaskRequired(issue.Key, ids, at)
}

// backwardScope is the scope a move back (fact) is read on: the owner's, at accepting, on the task
// it names or the one task there (actScopeWith); a phase worker's on the task its route names
// (intake.BackwardMove.Task), else the task of the run its claim runs (claimRunTask), else the
// plan's task that merges. The owner's
// move that names no task while none stands at accepting is read on the task that merges, whose
// phase the table's guard (or waitingRefusal) refuses as before. A run with no plan rows is its
// issue, which holds no task, so a move that names one, the owner's or a phase worker's, is refused
// (intake.TaskOfNoPlan).
func (e *Engine) backwardScope(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.BackwardMove) (TaskScope, *intake.Refusal, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	switch {
	case err != nil:
		return TaskScope{}, nil, err
	case stored == nil && fact.Task != "":
		return TaskScope{}, intake.TaskOfNoPlan(issue.Key, fact.Task), nil
	case stored == nil:
		return noPlanScope(issue), nil, nil
	}
	if fact.Requester == claim.RoleArchitect {
		s, ok, refusal := actScopeWith(issue, stored, fact.Task, phase.Accepting)
		if refusal != nil {
			return s, refusal, nil
		}
		if ok {
			s, err := scopeWithRun(ctx, e.store, tx, s)
			return s, nil, err
		}
		s, err = mergingScopeOn(issue, stored)
		s, err = scopeWithRunResult(ctx, e.store, tx, s, err)
		return s, nil, err
	}
	task := fact.Task
	if task == "" {
		// The task of the run the mover's claim runs, its open run else its latest at the issue's
		// generation (claimRunTask); a claim that runs none is read on the task that merges.
		if task, _, err = claimRunTask(ctx, e.store, tx, issue, fact.By); err != nil {
			return TaskScope{}, nil, err
		}
	}
	if task != "" {
		if s, ok := scopeOn(issue, stored, task); ok {
			s, err := scopeWithRun(ctx, e.store, tx, s)
			return s, nil, err
		}
	}
	s, err := mergingScopeOn(issue, stored)
	s, err = scopeWithRunResult(ctx, e.store, tx, s, err)
	return s, nil, err
}

// heldScope is the scope of the held task an owner's decision on a hold is of (retryOrEscalate):
// the task it names; else the one held task of the plan; and with none held, the first stopped task
// in task id order, whose hold its stop is (planHoldRefusal refuses its release). A task stands held
// where its own row holds it (TaskScope.standing, standsHeld): a held task, and a stopped one. A
// named task that does not stand held is refused (intake.TaskNotAtPhase), and so is a decision
// that names no task while two or more tasks are held (intake.TaskRequired). With no task held or
// stopped the scope is the zero one, which stands in no hold, and the decision changes nothing. A
// run with no plan rows holds no task, so no hold of it stands: a decision that names a task is
// refused (intake.TaskOfNoPlan), and one that names none changes nothing.
func (e *Engine) heldScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, *intake.Refusal, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	switch {
	case err != nil:
		return TaskScope{}, nil, err
	case stored == nil && task != "":
		return TaskScope{}, intake.TaskOfNoPlan(issue.Key, task), nil
	case stored == nil:
		s := noPlanScope(issue)
		if !standsHeld(s) {
			return TaskScope{}, nil, nil
		}
		return s, nil, nil
	}
	if task != "" {
		s, ok := scopeOn(issue, stored, task)
		switch {
		case !ok:
			return TaskScope{}, intake.TaskNotAtPhase(issue.Key, task, "", phase.Held), nil
		case !standsHeld(s):
			return TaskScope{}, intake.TaskNotAtPhase(issue.Key, task, s.at(), phase.Held), nil
		}
		s, err = scopeWithRun(ctx, e.store, tx, s)
		return s, nil, err
	}
	scopes := scopesOn(issue, stored)
	// Which tasks stand held, held or stopped, is the one rule record.HeldTasks reads, which a
	// retry of a held claim reads too (api's heldTaskOfClaim); each is taken on its scope.
	var held, stopped []TaskScope
	for _, task := range record.HeldTasks(issue, stored) {
		s := scopes[slices.IndexFunc(scopes, func(s TaskScope) bool { return s.walk.Task == task.Task })]
		if task.Stopped {
			stopped = append(stopped, s)
		} else {
			held = append(held, s)
		}
	}
	switch {
	case len(held) == 0 && len(stopped) > 0:
		s, err := scopeWithRun(ctx, e.store, tx, stopped[0])
		return s, nil, err
	case len(held) == 0:
		return TaskScope{}, nil, nil
	case len(held) == 1:
		s, err := scopeWithRun(ctx, e.store, tx, held[0])
		return s, nil, err
	}
	heldIDs := make([]string, len(held))
	for i, s := range held {
		heldIDs[i] = s.walk.Task
	}
	return TaskScope{}, intake.TaskRequired(issue.Key, heldIDs, phase.Held), nil
}

// standsHeld says whether s's task stands held (TaskScope.standing): in the phase held, with the
// hold it stands in.
func standsHeld(s TaskScope) bool {
	at, hold := s.standing()
	return at == phase.Held && hold != nil
}

// scopeAgain is s read again from the record in tx: the issue as it stands now and the scope of s's
// task on it (scopeOf), for a writer that acts on several tasks of one issue in one transaction
// (releaseHeldRoot, stopLostRoles, ReturnFromChildren), whose write for one task moved the issue
// the copy of the next was read from, and for one whose own write moved the issue s was read from
// (taskJoined, whose end of the step's wait puts that step among the issue's running steps).
func (e *Engine) scopeAgain(ctx context.Context, tx pgx.Tx, s TaskScope) (TaskScope, error) {
	issue, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil {
		return TaskScope{}, err
	}
	if issue == nil {
		return TaskScope{}, fmt.Errorf("read %s again for task %s: the record holds no such issue", s.issue.Key, s.walk.Task)
	}
	return e.scopeOf(ctx, tx, *issue, s.walk.Task)
}

// scopePullRequest reads whole the own pull request of s's task: the one its applicable run names,
// the run s holds, else the latest run of its task's place at its generation, open or ended
// (record.Store.PullRequestOfLatestRun), none where that run names none; before that place has a
// run, the stored task's own (record.Store.PullRequestOfTask); and for a scope with no task row,
// the issue's merge pull request. A run that began before a correction moved the issue can name a
// pull request of the repository the issue left, which is none of the issue's (issuesOwn).
func (e *Engine) scopePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope) (*record.PullRequest, error) {
	switch {
	case s.run != (record.StepRef{}):
		pr, err := e.store.PullRequestOfRun(ctx, tx, s.run)
		return e.issuesOwn(s, pr), err
	case s.taskID == (record.TaskID{}):
		return e.store.MergePullRequest(ctx, tx, s.issue.Key)
	}
	pr, ran, err := e.store.PullRequestOfLatestRun(ctx, tx, s.taskID, s.walk.Place)
	if err != nil || ran {
		return e.issuesOwn(s, pr), err
	}
	return e.store.PullRequestOfTask(ctx, tx, s.taskID)
}

// scopePullRequestRow reads what scopePullRequest reads, by the same rule, run first
// (runPullRequestRow), as its row alone: none of what it remembers of its settled heads, and a
// record PutPullRequest refuses. It is the read of a handler that writes the record back nowhere
// and reads neither its SettledHeads nor its head run's Settled (handoff, backward, signOff and the
// sign_off route's judgement, SignOffRefusal, and the merge-state read after a reviewer's
// completion, askMergeState).
func (e *Engine) scopePullRequestRow(ctx context.Context, tx pgx.Tx, s TaskScope) (*record.PullRequest, error) {
	pr, ran, err := e.runPullRequestRow(ctx, tx, s)
	switch {
	case err != nil || ran:
		return pr, err
	case s.taskID != (record.TaskID{}):
		return e.store.PullRequestRowOfTask(ctx, tx, s.taskID)
	}
	return e.store.MergePullRequestRow(ctx, tx, s.issue.Key)
}

// runPullRequestRow is the row of the pull request s's applicable run names, and whether s has
// such a run: the run s holds (record.Store.PullRequestRowOfRun), else the latest run of s's task
// at its place, open or ended, of its generation (record.Store.PullRequestRowOfLatestRun). A run
// that names no pull request is still the applicable run, true with no row, whose readers never
// rank the task's branch again, and so is a run that names a pull request its issue left behind on
// another repository (issuesOwn). A scope with no task row and a place with no run of that
// generation yet answer false, where a caller keeps the lookup it makes before the task's first
// run.
func (e *Engine) runPullRequestRow(ctx context.Context, tx pgx.Tx, s TaskScope) (*record.PullRequest, bool, error) {
	switch {
	case s.run != (record.StepRef{}):
		pr, err := e.store.PullRequestRowOfRun(ctx, tx, s.run)
		return e.issuesOwn(s, pr), true, err
	case s.taskID == (record.TaskID{}):
		return nil, false, nil
	}
	pr, ran, err := e.store.PullRequestRowOfLatestRun(ctx, tx, s.taskID, s.walk.Place)
	return e.issuesOwn(s, pr), ran, err
}

// issuesOwn is pr, the pull request a run of s's task names, where it is the issue's, and nil
// where the issue left it behind on another repository (LeftBehind): a run that began before a
// correction moved the issue names the pull request of the repository it left, whose close or
// merge the workflow writes on its row alone and which no reader of the issue's work takes as the
// issue's.
func (e *Engine) issuesOwn(s TaskScope, pr *record.PullRequest) *record.PullRequest {
	if pr != nil && e.LeftBehind(&s.issue, pr) {
		return nil
	}
	return pr
}

// ownAmong is the pull request among prs, the rows of the issue's tasks
// (record.Store.TaskPullRequests or TaskPullRequestRows), that s's applicable run names
// (runPullRequestRow), nil where the run names none or prs holds none of it; where s has no run,
// the first row of s's task (pullRequestOfTaskIn).
func (e *Engine) ownAmong(ctx context.Context, tx pgx.Tx, s TaskScope, prs []record.PullRequest) (*record.PullRequest, error) {
	own, ran, err := e.runPullRequestRow(ctx, tx, s)
	switch {
	case err != nil:
		return nil, err
	case !ran:
		return pullRequestOfTaskIn(prs, s.pullRequestTask()), nil
	case own == nil:
		return nil, nil
	}
	if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return e.samePullRequest(pr, *own) }); at >= 0 {
		return &prs[at], nil
	}
	return nil, nil
}

// pullRequestTask is the task a pull request of s's task names (record.PullRequest.Task), which
// record.Store.PullRequestOfTask reads by: s's task, and "" for a run with no plan rows, whose row
// is the issue's own. The one task of a plan of one holds the issue's branch
// (record.StoredPlan.TaskOfBranch), so each of them reads the issue's pull request.
func (s TaskScope) pullRequestTask() string {
	if s.plan == nil {
		return ""
	}
	return s.walk.Task
}

// PromotedScope is the scope of role's first open step of issue: the scope of the task whose step
// role works among the steps that take work (OpenStepsOf, the first in task id order), else the
// plan's task that merges. A run with no plan rows is its issue. Where role works a later step of
// the join that task stands at, the scope is that step's view (TaskScope.of) with that step's own
// run, so the entry it raises, its task and its step record are that step's own. The promotion of
// a re-admitted tree (admit's startMidPhaseMembers) does not read it: it starts each open step's
// worker on that step's own scope (OpenStepWorkers' Scope, StartPromotedWorker), so two open steps
// of one role each start on their own task, and a hand-over reads the scope of its carried wait's
// owner (TaskStepScope). Tests read it for the scope of a role's step.
func (e *Engine) PromotedScope(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	open := OpenStepsOf(issue)
	if at := slices.IndexFunc(open, func(step record.RunningStep) bool { return step.Role == role }); at >= 0 {
		if s, ok := scopeOn(issue, stored, open[at].Task); ok {
			return scopeWithRun(ctx, e.store, tx, s.of(role))
		}
	}
	s, err := mergingScopeOn(issue, stored)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

// TaskStepScope is the scope of task of issue at its generation, with its stored run attached, and
// the role of the running step that task stands at (record.Issue.Running), "" where it stands at
// none; a run with no plan rows is its issue, whose one step is its task's. It is what a hand-over
// holds its carried wait's start on (admit's readmit): the scope and the worker of the task whose
// start the wait held, never a role's first step among the tasks.
func (e *Engine) TaskStepScope(ctx context.Context, tx pgx.Tx, issue record.Issue, task string) (TaskScope, claim.Role, error) {
	var role claim.Role
	for _, step := range issue.Running {
		if step.Task == task || task == "" && step.Task == defaultTask {
			role = step.Role
			break
		}
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), role, err
	}
	s, ok := scopeOn(issue, stored, task)
	if !ok {
		return TaskScope{}, "", fmt.Errorf("read the scope of task %s of %s at generation %d: its plan holds no such task", task, issue.Key, issue.Generation)
	}
	s, err = scopeWithRun(ctx, e.store, tx, s)
	return s, role, err
}

// putScope is the write of the issue a step handler acts on: it writes the issue s was read for
// where its tasks and its own states put it (tasksStanding, derivedStanding over the plan read
// again in tx, which holds every write of s's task the caller made before), whatever the plan's
// count of tasks, and answers the issue as written (putScopeAt). Every writer that holds or stops
// s's task sets that state on s's walk before it calls, and every writer of an own state of the
// issue sets it on s's issue (moveTask), so the derivation reads what the caller wrote.
func (e *Engine) putScope(ctx context.Context, tx pgx.Tx, s *TaskScope) (record.Issue, error) {
	return e.putScopeWithFinish(ctx, tx, s, false)
}

// putScopeWithFinish carries the caller's finish signal through the standing read. The stored plan
// cannot supply that signal: later writes see the same passed state.
func (e *Engine) putScopeWithFinish(ctx context.Context, tx pgx.Tx, s *TaskScope, taskFinished bool) (record.Issue, error) {
	at, hold, stored, err := e.tasksStanding(ctx, tx, *s)
	if err != nil {
		return record.Issue{}, err
	}
	return e.putScopeAt(ctx, tx, s, at, hold, stored, nil, taskFinished)
}

// putScopeAt is putScope's write of the issue once its standing is read (tasksStanding): at and
// hold where its tasks and its own states put it, and stored the plan they were read from. Before
// writing done it asks the open-change judge if a change is open, or starts verification if the
// current generation merged. Where the phase is not the one the record's copy names, the issue
// takes the status the parent decision chooses in verifying (applyVerifyingStatus), or the Dispatch
// status of another phase where it has one and the issue shows another, and the run's mark
// (record.Issue.TakenBack) where that phase carries a run. The copy is written by the
// one writer (putStanding), and s holds the issue as written and the plan read. A caller that has
// a move reason (arrive) passes it for the status write, even if the phase does not change.
// taskFinished belongs to the move that passed the task's last step, not to every write while the
// task stands passed. The open-change judge uses it to ask for more work only on that move.
func (e *Engine) putScopeAt(ctx context.Context, tx pgx.Tx, s *TaskScope, at phase.Phase, hold *record.Hold, stored *record.StoredPlan, moveReason *string, taskFinished bool) (record.Issue, error) {
	issue := s.issue
	enterWait, judgeChange := false, false
	if at == phase.Done && InWorkflow(issue) && issue.Phase != phase.Verifying {
		if worksOpenChange(issue) {
			issue.OwnState, issue.Running = record.IssueStateNone, nil
			at, hold, judgeChange = issue.Phase, issue.Hold, true
		} else {
			merged, err := e.ownPullRequestMergedInRun(ctx, tx, issue)
			if err != nil {
				return record.Issue{}, err
			}
			if merged {
				issue.OwnState = record.IssueVerifying
				at, enterWait = phase.Verifying, true
			}
		}
	}
	if at != issue.Phase || moveReason != nil || judgeChange {
		reason := ""
		if moveReason != nil {
			reason = *moveReason
		}
		if at == phase.Verifying {
			decision := parentStatusDecision(issue, at, false, false, false)
			if err := e.applyVerifyingStatus(ctx, tx, &issue, decision, reason); err != nil {
				return record.Issue{}, err
			}
		} else {
			status := PhaseStatus(at)
			if err := e.status(ctx, tx, issue, status, reason); err != nil {
				return record.Issue{}, err
			}
			if status != "" {
				issue.Status = status
			}
		}
		if at != issue.Phase && carriesRun(at) {
			issue.TakenBack = true
		}
	}
	written, err := e.putStanding(ctx, tx, issue, at, hold)
	if err != nil {
		return record.Issue{}, err
	}
	s.issue, s.plan = written, stored
	if judgeChange {
		if err := e.judgeOpenChange(ctx, tx, written, nil, taskFinished); err != nil {
			return record.Issue{}, err
		}
		fresh, err := e.scopeAgain(ctx, tx, *s)
		*s = fresh
		return fresh.issue, err
	}
	if enterWait {
		old, err := storedWaitOf(written)
		if err != nil {
			return record.Issue{}, err
		}
		entered, view, err := e.storeEnteredWait(ctx, tx, s, old.Ended, e.now())
		if err != nil {
			return record.Issue{}, err
		}
		return entered, e.waitEntered(ctx, tx, entered, view, nil)
	}
	var taskID record.TaskID
	if stored != nil {
		if row, ok := stored.TaskOf(s.walk.Task); ok {
			taskID = row.ID
		}
	}
	s.taskID = taskID
	refreshed, err := scopeWithRun(ctx, e.store, tx, *s)
	*s = refreshed
	return written, err
}

// carriesRun is record.Issue.CarriesRun's rule over a phase the issue is about to be written at:
// neither admitted nor done.
func carriesRun(p phase.Phase) bool {
	return p != phase.Admitted && p != phase.Done
}

// putStanding is the one writer of the copy of an issue's phase and hold (issues.phase, held_from,
// hold_reason and observed_step_role, record.Store.PutStanding): it writes issue, with at and hold,
// where the one function puts it (derivedStanding), for Dispatch's status and Dispatch's API, and
// answers the issue as written, its copy at at and hold. Every write of an issue goes through it:
// a step handler's (putScope) and the aggregate write of the workflow and of admission
// (WriteIssue). No caller hands it a phase of its own: each moves a task or sets the issue's own
// states, and the function reads those. A write that puts an issue into the hold of its plan's
// unrecorded needs (record.HoldPlanSinks) out of a copy not so held begins that hold
// (sinksHoldBegan), whichever writer first derives it: a load, the boot, a first step, a carry, or
// the move of a task that leaves its plan with no one task that merges.
func (e *Engine) putStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, hold *record.Hold) (record.Issue, error) {
	// A write of the wait must keep the change in its current phase, so the next read goes
	// to the open-change judge even when no tasks remain. An explicit leave still ends it.
	if at == phase.Done && issue.OwnState != record.IssueDone && worksOpenChange(issue) {
		at, hold = issue.Phase, issue.Hold
	}
	if err := e.store.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: hold}); err != nil {
		return record.Issue{}, err
	}
	prior := issue
	issue.Phase, issue.Hold = at, hold
	if !record.TracksIssueWrites(ctx) {
		if err := e.refreshCloseWaits(ctx, tx, issue); err != nil {
			return record.Issue{}, err
		}
	}
	if record.HeldFor(issue, record.HoldPlanSinks) && !record.HeldFor(prior, record.HoldPlanSinks) {
		if err := e.sinksHoldBegan(ctx, tx, prior, issue); err != nil {
			return record.Issue{}, err
		}
	}
	return issue, nil
}

// tasksStanding is where the issue s was read for stands for its tasks and its own states as tx
// holds them now (derivedStanding, over the plan read again, which holds every write of a task the
// caller made before, and over today's walk for a run with no plan rows), with that plan: the phase
// and the hold putScope writes it in. The return out of awaiting_children (ReturnFromChildren) and
// the move of a task (arrive) read it before their write, for the one status of the phase its tasks
// put the issue in.
func (e *Engine) tasksStanding(ctx context.Context, tx pgx.Tx, s TaskScope) (phase.Phase, *record.Hold, *record.StoredPlan, error) {
	stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return "", nil, nil, err
	}
	if stored == nil && s.plan != nil {
		return "", nil, nil, fmt.Errorf("put %s at generation %d: its plan rows are gone", s.issue.Key, s.issue.Generation)
	}
	at, hold := derivedStanding(s.issue, walksOf(s.issue.Key, stored))
	return at, hold, stored, nil
}

// derivedStanding is the one function of where an issue stands, its phase and its hold: from the
// walk of each of its tasks (issuePhaseOfTasks, over the plan rows: each task's state, place and
// hold reason, and the phase its step runs as; today's walk at no act for a run with no plan rows)
// and the issue's own states that no task row holds, kept over it: a root that waits on a person
// (record.Issue.Awaiting) stands in awaiting_person over admitted; an issue whose own state is done
// (record.IssueDone) stands in done over admitted, as a generation parked at done with no task run
// does; an issue whose merged work's close waits (record.IssueVerifying) stands in verifying over
// the done of its tasks, the task that merges done at its merge (enterVerifying), and over the
// admitted of a run with no plan rows; and a parent whose wait on its open Dispatch children
// (record.Issue.ChildrenWait, which the admission pass reads against Dispatch's open children)
// holds the start of one of its tasks, its owner (record.Issue.WaitHolds, waitingOwner), stands
// where its other tasks' work puts it while one of them runs, and in awaiting_children once none
// runs. The owner counts as unfinished work: no move of another task, its last among them, puts the
// issue in done, verifying or admitted while the owner waits, and a running task of the same phase
// as the start the wait holds is no owner and stands where its own work stands. It reads the copy
// the record keeps for Dispatch (record.Issue.Phase, record.Issue.Hold) for one thing alone, below;
// so a generation with no plan rows and no state of its own stands at admitted, and a copy left
// stale is written over at the next write. The one writer writes what it answers (putStanding).
//
// While the issue's own state is verifying, a running task whose step waits for that verifying
// (record.StepWaitVerifying: the guard of the settle held its rejoin or its return, core's
// waitVerifying) runs no step and waits on no prerequisite, as a passed task does
// (heldForVerifying): the verifying it waits for is the issue's own, so the issue stands in
// verifying, where its close, its next change and the owner's tell reach it, and either close, of a
// tree that lingers or not (closeLingeringMember, leave), ends the wait by moving every task
// (endTasks). Read as running, it would keep the issue at its own phase,
// where nothing ends the verifying that holds it (LEGION's (B'): no state with no move).
//
// Over every one of those, an issue whose change has not merged and whose plan is two or more
// tasks with no needs among them, with no one task that merges, stands held for it
// (record.HoldPlanSinks, sinksHeld), at merging included: no task of such a plan merges, and the
// workflow core steps none of its work. The hold ends with the version that records the needs of
// its tasks, as every version intake takes does. Whether the change merged is the issue's record,
// never where its tasks put it (record.ChangeMerged: its copy in verifying or done, or its own state
// verifying or done): tasks that each stand done or passed derive done with no merge of the issue
// taken, as a person's merge of one held task's pull request leaves them (takeHeldTaskMerge), and
// such an issue stays held, its hold never lost to a write between. An issue whose record shows its
// change merged, or its close, stands where its tasks put it.
func derivedStanding(issue record.Issue, tasks []Walk) (phase.Phase, *record.Hold) {
	at, hold := tasksStandingOf(issue, tasks)
	if record.ChangeMerged(issue) || !sinksHeld(tasks) {
		return at, hold
	}
	return phase.Held, &record.Hold{From: sinksHoldFrom(issue, at, hold), Reason: record.HoldPlanSinks}
}

// tasksStandingOf is derivedStanding before the hold of a plan's unrecorded needs: where
// issue's tasks and its own states put it.
func tasksStandingOf(issue record.Issue, tasks []Walk) (phase.Phase, *record.Hold) {
	if issue.OwnState == record.IssueVerifying {
		tasks = heldForVerifyingAsPassed(tasks)
	}
	if owner := waitingOwner(issue, tasks); owner >= 0 {
		if at, _, runs := tasksPhaseBesides(tasks, owner); runs {
			return at, nil
		}
		return phase.AwaitingChildren, nil
	}
	at, hold := issuePhaseOfTasks(tasks)
	switch {
	case at == phase.Admitted && issue.Awaiting != nil:
		return phase.AwaitingPerson, nil
	case (at == phase.Admitted || at == phase.Done) && issue.OwnState == record.IssueVerifying:
		return phase.Verifying, nil
	case at == phase.Admitted && issue.OwnState == record.IssueDone:
		return phase.Done, nil
	}
	return at, hold
}

// sinksHeld says whether tasks, the walk of each task of an issue's run, are of a plan of two or
// more tasks with no needs among them and no one task that merges, the hold of its plan's
// unrecorded needs (record.SinksHold): two or more walks, none with needs
// (record.NeedsUnrecorded), and no walk merges, as walksOf marks the one task that merges
// (Walk.Merges, record.MergingTaskOf: one at its merge with every other done). Never for a run
// with no plan rows, whose one walk merges, nor for a plan whose needs are recorded, whatever
// number of its tasks no task needs.
func sinksHeld(tasks []Walk) bool {
	if len(tasks) == 0 || !tasks[0].Stored || !record.NeedsUnrecorded(tasks, func(w Walk) []string { return w.Needs }) {
		return false
	}
	return !slices.ContainsFunc(tasks, func(w Walk) bool { return w.Merges })
}

// sinksHoldFrom is the phase the hold of a plan's unrecorded needs is from, where issue's
// tasks and own states put it at at with hold (tasksStandingOf), its change not merged: the origin
// of the hold it stood in (none where the record knows none), and else a phase a hold is from
// (issues_held_from_check) for each wait of the issue's own: no act (admitted) for a root that waits
// on a person before its first step, and the start the wait on its open children holds. Tasks that
// each stand done or passed with no merge of the issue taken put it at done (or verifying): what it
// lacks is its merge, so its hold is from merging.
func sinksHoldFrom(issue record.Issue, at phase.Phase, hold *record.Hold) phase.Phase {
	switch at {
	case phase.Held:
		if hold == nil {
			return ""
		}
		return hold.From
	case phase.AwaitingPerson:
		return phase.Admitted
	case phase.AwaitingChildren:
		if issue.ChildrenWait != nil {
			return issue.ChildrenWait.Start
		}
		return phase.Admitted
	case phase.Done, phase.Verifying:
		return phase.Merging
	}
	return at
}

// waitingOwner is the index in tasks of the task whose start issue's wait on its open Dispatch
// children holds (record.Issue.WaitHolds: the wait's owner, running at the phase of that start),
// and -1 where no task stands so: an issue with no wait, and a run with no plan rows, whose walk
// names no stored task.
func waitingOwner(issue record.Issue, tasks []Walk) int {
	if !issue.WaitsOnChildren() {
		return -1
	}
	return slices.IndexFunc(tasks, func(w Walk) bool { return issue.WaitHolds(w.planTask(), w.placePhase()) })
}

// holdTask holds s's task at its place for reason (record.Store.HoldTask), for a run with plan
// rows whatever the plan's count of tasks, and sets that state on s's walk, which putScope's
// derivation reads: every hold of a step is written on its task row, so the issue's hold is derived
// from its tasks. A held task takes the new reason and keeps whether its hold's origin is unknown
// (Walk.HoldOriginUnknown), on its row and on the walk. A run with no plan rows has no task row to
// hold.
func (e *Engine) holdTask(ctx context.Context, tx pgx.Tx, s *TaskScope, reason record.HoldReason) error {
	if !s.walk.Stored {
		return nil
	}
	if err := e.store.HoldTask(ctx, tx, s.taskID, reason); err != nil {
		return err
	}
	s.walk.State, s.walk.HoldReason = record.TaskHeld, reason
	return nil
}

// releaseTask writes s's task free of its hold, with no hold reason and no unknown origin of its
// hold (record.Store.ReleaseTask), where it is held, and sets that state on s's walk as the store
// writes it: running again at its place where it stands at an act, and waiting at no act for its
// first act where it stands at none. It is the scope's release of its own held task, which the
// retry of a held step makes before it writes the issue (retryPhase), so a retry releases the task
// it is of and no other. A task that is not held, and a run with no plan rows, have nothing to
// release. The writes that end an issue's hold with no task of their own release each held task of
// the issue (ReleaseHeldTasks).
func (e *Engine) releaseTask(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	if !s.walk.Stored || s.walk.State != record.TaskHeld {
		return nil
	}
	if err := e.store.ReleaseTask(ctx, tx, s.taskID); err != nil {
		return err
	}
	released := record.TaskRunning
	if !s.walk.Place.Started() {
		released = record.TaskWaiting
	}
	s.walk.State, s.walk.HoldReason, s.walk.HoldOriginUnknown = released, "", false
	return nil
}
