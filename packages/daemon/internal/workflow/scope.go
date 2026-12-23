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

func (s TaskScope) standing() (phase.Phase, *record.Hold) {
	if !s.walk.Stored {
		return derivedStanding(s.issue, []Walk{s.walk})
	}
	return record.StandingOfTask(s.issue, s.walk.planTask(), s.walk.Line)
}

func (s TaskScope) at() phase.Phase {
	at, _ := s.standing()
	return at
}

func (s TaskScope) hold() *record.Hold {
	_, hold := s.standing()
	return hold
}

func (s TaskScope) standsAt() phase.Phase {
	return record.StandsAtOf(s.standing())
}

func (s TaskScope) placedAt() phase.Phase {
	return record.PlacedAtOf(s.standing())
}

func (s TaskScope) heldFor(reason record.HoldReason) bool {
	at, hold := s.standing()
	return record.HeldForOf(at, hold, reason)
}

func (s TaskScope) workPhase() phase.Phase {
	return s.walk.workPhase(s.issue)
}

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

func (s TaskScope) joinsReview(p phase.Phase) bool {
	return standsAtStep(p) && s.walk.joinedPlace(claim.RoleReviewer) > 0
}

func standsAtStep(p phase.Phase) bool {
	return p == phase.Step || slices.Contains(phase.Order, p)
}

func (s TaskScope) reviewOpen() bool {
	at := s.at()
	return at == phase.Reviewing || s.reviewerRunsAt(at)
}

func (s TaskScope) reviewRoundOpen() bool {
	at, hold := s.standing()
	return at == phase.Reviewing || s.reviewerRunsAt(at) || hold == nil && s.joinsReview(at)
}

func (s TaskScope) reviewRoundStands() bool {
	at := s.standsAt()
	return at == phase.Reviewing || s.reviewerRunsAt(at) || s.joinsReview(at)
}

func (s TaskScope) roundAt() phase.Phase {
	if s.reviewRoundOpen() {
		return phase.Reviewing
	}
	return s.at()
}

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

func (e *Engine) worksAt(ctx context.Context, tx pgx.Tx, s TaskScope, p phase.Phase, role claim.Role) (bool, error) {
	roles, err := workingRoles(ctx, e.store, tx, s, p)
	return slices.Contains(roles, role), err
}

func heldAsWritten(written record.Issue) bool {
	return written.Phase == phase.Held && written.Hold != nil
}

// Task is the id of s's task: a task of the plan, or defaultTask for a run with no plan rows.
func (s TaskScope) Task() string { return s.walk.Task }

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

func scopeOn(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool) {
	row, ok := stored.TaskOf(task)
	if !ok {
		return TaskScope{}, false
	}
	merging, _ := stored.MergingTask()
	return scopeOfTask(issue, stored, row, merging), true
}

func scopeOfTask(issue record.Issue, stored *record.StoredPlan, row record.PlanTask, merging string) TaskScope {
	return TaskScope{issue: issue, walk: walkOfTask(issue.Key, stored, row, merging), plan: stored, taskID: row.ID}
}

func noPlanScope(issue record.Issue) TaskScope {
	return TaskScope{issue: issue, walk: todaysWalk()}
}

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

func scopeWithRunResult(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope, err error) (TaskScope, error) {
	if err != nil {
		return s, err
	}
	return scopeWithRun(ctx, store, tx, s)
}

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

func scopeOrNoPlan(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool) {
	if stored == nil {
		return noPlanScope(issue), true
	}
	return scopeOn(issue, stored, task)
}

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

func (e *Engine) mergingScope(ctx context.Context, tx pgx.Tx, issue record.Issue) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	s, err := mergingScopeOn(issue, stored)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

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

func (e *Engine) standingScope(ctx context.Context, tx pgx.Tx, issue record.Issue) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	s, err := standingScopeOn(issue, stored)
	return scopeWithRunResult(ctx, e.store, tx, s, err)
}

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

func pullRequestScope(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (TaskScope, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return noPlanScope(issue), err
	}
	s, err := pullRequestScopeIn(issue, stored, pr)
	return scopeWithRunResult(ctx, store, tx, s, err)
}

func pullRequestScopeIn(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) (TaskScope, error) {
	if stored == nil {
		return noPlanScope(issue), nil
	}
	if s, ok := pullRequestScopeOn(issue, stored, pr); ok {
		return s, nil
	}
	return mergingScopeOn(issue, stored)
}

func pullRequestScopeOn(issue record.Issue, stored *record.StoredPlan, pr record.PullRequest) (TaskScope, bool) {
	task, ok := stored.TaskOfBranch(issue, pr.Repo, pr.Branch)
	if !ok {
		return TaskScope{}, false
	}
	return scopeOn(issue, stored, task)
}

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

func pullRequestIssueScope(ctx context.Context, store record.Store, tx pgx.Tx, pr record.PullRequest) (TaskScope, bool, error) {
	issue, err := store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return TaskScope{}, false, err
	}
	s, err := pullRequestScope(ctx, store, tx, *issue, pr)
	return s, err == nil, err
}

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

func scopeOfStepOn(issue record.Issue, stored *record.StoredPlan, step record.RunningStep) (TaskScope, error) {
	s, ok := scopeOrNoPlan(issue, stored, step.Task)
	if !ok {
		return TaskScope{}, fmt.Errorf("read %s at generation %d for the step of task %s: its plan holds no such task", issue.Key, issue.Generation, step.Task)
	}
	return s.of(step.Role), nil
}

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

func heldOrStoppedOf(issue record.Issue, stored *record.StoredPlan, role claim.Role) (TaskScope, bool) {
	for _, s := range scopesOn(issue, stored) {
		if (s.walk.State == record.TaskHeld || s.walk.State == record.TaskStopped) && s.walk.endingRole(s.standsAt()) == role {
			return s, true
		}
	}
	return TaskScope{}, false
}

func scopeOrStanding(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, error) {
	if s, ok := scopeOn(issue, stored, task); ok {
		return s, nil
	}
	return standingScopeOn(issue, stored)
}

func tokenAgent(token claim.Token) claim.Agent {
	_, agent, _ := token.Cut()
	return agent
}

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

func claimRunTask(ctx context.Context, store record.Store, tx pgx.Tx, issue record.Issue, token claim.Token) (string, bool, error) {
	run, ran, err := claimRun(ctx, store, tx, issue, token)
	if err != nil || !ran {
		return "", false, err
	}
	return run.Ref.Task().String(), true, nil
}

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

func standsHeld(s TaskScope) bool {
	at, hold := s.standing()
	return at == phase.Held && hold != nil
}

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

func (e *Engine) issuesOwn(s TaskScope, pr *record.PullRequest) *record.PullRequest {
	if pr != nil && e.LeftBehind(&s.issue, pr) {
		return nil
	}
	return pr
}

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

func (e *Engine) putScope(ctx context.Context, tx pgx.Tx, s *TaskScope) (record.Issue, error) {
	return e.putScopeWithFinish(ctx, tx, s, false)
}

func (e *Engine) putScopeWithFinish(ctx context.Context, tx pgx.Tx, s *TaskScope, taskFinished bool) (record.Issue, error) {
	at, hold, stored, err := e.tasksStanding(ctx, tx, *s)
	if err != nil {
		return record.Issue{}, err
	}
	return e.putScopeAt(ctx, tx, s, at, hold, stored, nil, taskFinished)
}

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
		status := PhaseStatus(at)
		if err := e.status(ctx, tx, issue, status, reason); err != nil {
			return record.Issue{}, err
		}
		if status != "" {
			issue.Status = status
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

func carriesRun(p phase.Phase) bool {
	return p != phase.Admitted && p != phase.Done
}

func (e *Engine) putStanding(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, hold *record.Hold) (record.Issue, error) {
	if at == phase.Done && issue.OwnState != record.IssueDone && worksOpenChange(issue) {
		at, hold = issue.Phase, issue.Hold
	}
	if err := e.store.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: hold}); err != nil {
		return record.Issue{}, err
	}
	prior := issue
	issue.Phase, issue.Hold = at, hold
	if record.HeldFor(issue, record.HoldPlanSinks) && !record.HeldFor(prior, record.HoldPlanSinks) {
		if err := e.sinksHoldBegan(ctx, tx, prior, issue); err != nil {
			return record.Issue{}, err
		}
	}
	return issue, nil
}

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

func derivedStanding(issue record.Issue, tasks []Walk) (phase.Phase, *record.Hold) {
	at, hold := tasksStandingOf(issue, tasks)
	if record.ChangeMerged(issue) || !sinksHeld(tasks) {
		return at, hold
	}
	return phase.Held, &record.Hold{From: sinksHoldFrom(issue, at, hold), Reason: record.HoldPlanSinks}
}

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

func sinksHeld(tasks []Walk) bool {
	if len(tasks) == 0 || !tasks[0].Stored || !record.NeedsUnrecorded(tasks, func(w Walk) []string { return w.Needs }) {
		return false
	}
	return !slices.ContainsFunc(tasks, func(w Walk) bool { return w.Merges })
}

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

func waitingOwner(issue record.Issue, tasks []Walk) int {
	if !issue.WaitsOnChildren() {
		return -1
	}
	return slices.IndexFunc(tasks, func(w Walk) bool { return issue.WaitHolds(w.planTask(), w.placePhase()) })
}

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
