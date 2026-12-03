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
// transaction: the copy of the issue read for that task, the task's walk, and the plan both were
// read from. For a run with plan rows the copy stands where its task stands (scopeOn) and names
// the task (record.Issue.ViewTask, which the store refuses to write), whatever the plan's count of
// tasks; a run with no plan rows is its issue itself, walking today's line (noPlanScope). Every
// function that starts, moves, holds, stops or restarts a step takes one, and its fields are
// unexported, so no package but workflow can make or change a scope: a bare record.Issue reaches
// no step, and the one place a run with no plan rows becomes a scope is noPlanScope.
type TaskScope struct {
	issue record.Issue
	walk  Walk
	plan  *record.StoredPlan
}

// Task is the id of s's task: a task of the plan, or defaultTask for a run with no plan rows.
func (s TaskScope) Task() string { return s.walk.Task }

// textNamesTask says whether arrive's journal line and the held notice's summary (heldSummary)
// name s's task: they do only where s's plan holds more than one task, and a plan of one task, and
// a run with no plan rows, write them with no task in them. These two texts alone read it. The
// texts about a task's returns name the task whatever the plan's count of tasks, for every run
// with plan rows: the notices and the prompts (taskLabel) and the messages on the issue
// (taskSentence).
func textNamesTask(s TaskScope) bool { return s.plan != nil && len(s.plan.Tasks) > 1 }

// waitsByTask is the one rule of where the move of s's task into awaiting_children writes the start
// it holds (awaitChildren): on the task's own row (record.PlanTask.HeldStart, Walk.HeldStart) where
// s's plan holds a choice of tasks, so each task keeps the start its issue's open children hold and
// the return sends each of them to its own task's agent (ReturnFromChildren), with the issue's wait
// written from those starts; and on the issue alone (record.Issue.ChildrenWait) for a plan of one
// task: it writes its wait on the issue, as a run with no plan rows does, and only the words that
// name its task differ. The readers of a wait read it by what the tasks hold
// (record.StoredPlan.HoldsStarts), not by this count.
func waitsByTask(s TaskScope) bool { return s.plan != nil && len(s.plan.Tasks) > 1 }

// hookReachesTaskAlone is the one rule of whom a work-back hook that s's task's returns fired
// prompts (hookReaches): where s's plan holds a choice of tasks, only the roles that work a phase
// of s's task's line (taskWorks), and no role the task has no step of, since the role's phases row
// can name an agent of another task: at the hook of a task, Legion prompts only the roles of that
// task. A plan of one task prompts each role the hook names, as a run with no plan rows does: the
// same roles, and only the words that name its task differ (taskLabel, taskSentence). Each prompt
// names the claim of the worker on its role's step of s's task (fireHook, workerNamed): the agent
// of that step where claims go by task (claimsByTask), and the claim the role's phases row names
// for a plan of one task and a run with no plan rows.
func hookReachesTaskAlone(s TaskScope) bool { return s.plan != nil && len(s.plan.Tasks) > 1 }

// claimsByTask is the one rule of whose claim works a role's step of a task of stored, the plan of
// an issue's run (Engine.stepWorker): where the plan holds a choice of tasks, the agent the plan
// names for that task's step (taskWorker), since the role's one phases row runs the step of
// whichever task's entry came last and names the claim of the last completion on it, which can be
// another task's agent; a plan of one task, and a run with no plan rows, read the claim the role's
// phases row names (record.WorkerClaim).
func claimsByTask(stored *record.StoredPlan) bool { return stored != nil && len(stored.Tasks) > 1 }

// taskWorker is the claim of the agent stored, the plan of issue's run, names for role's step of
// the task issue is a copy of (record.Issue.ViewTask, scopeOfRow) where claims go by task
// (claimsByTask): the name of the agent of the task's one step of role (a task names a role at one
// step, plan.Supported), record.PlanStep.AgentName, as a token of issue's project
// (claim.AgentToken). ok is false where the role's phases row is read instead (Engine.stepWorker):
// a plan of one task, a run with no plan rows, a copy read for no task, an issue whose key names no
// claim (recordsSteps), a task with no step of role - its retro and its merge among them - a step
// of the key owner, whose agent is the owner of the issue's acceptance, and a step the plan's write
// gave no name (record.NameAgents).
func taskWorker(issue record.Issue, stored *record.StoredPlan, role claim.Role) (claim.Token, bool, error) {
	if !claimsByTask(stored) || issue.ViewTask == "" || !recordsSteps(issue) {
		return "", false, nil
	}
	steps := stored.Steps[issue.ViewTask]
	at := slices.IndexFunc(steps, func(step record.PlanStep) bool { return claim.Role(step.Role) == role })
	if at < 0 {
		return "", false, nil
	}
	name := steps[at].AgentName()
	if name == "" {
		return "", false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", false, err
	}
	token, err := claim.AgentToken(project, issue.Key, name)
	return token, err == nil, err
}

// heldSummary is what a held notice of s's task says of the step it holds (heldTaskSummary): its
// owner reads which of its tasks is held only where the plan holds a choice of them
// (textNamesTask), so a plan of one task, and a run with no plan rows, say none.
func heldSummary(s TaskScope) string {
	if !textNamesTask(s) {
		return ""
	}
	return heldTaskSummary(s.walk)
}

// heldTaskSummary is what the held notice of one task of a plan of several says of the step it
// holds, so its owner reads which of its tasks is held: `task <id>, step <i>`, or the task's retro
// or its merge.
func heldTaskSummary(w Walk) string {
	switch w.Place.Kind {
	case record.PlaceRetro:
		return fmt.Sprintf("task %s, its retro", w.Task)
	case record.PlaceMerge:
		return fmt.Sprintf("task %s, its merge", w.Task)
	}
	return fmt.Sprintf("task %s, step %d", w.Task, w.Place.Position)
}

// StepKey is the step of s's task the copy stands in, as a phases row keys it
// (record.PhaseRow.StepTask, StepPlace, which enter writes): the task and the place of the step
// (placeOnWalk), from 1 for a step and 0 for the retro and the merge; ("", 0) for a run with no
// plan rows and for a task at no act.
func (s TaskScope) StepKey() (string, int) {
	place, _, _, ok := placeOnWalk(s.walk, record.StandsAt(s.issue))
	if s.plan == nil || !ok {
		return "", 0
	}
	return s.walk.Task, place.Place
}

// scopeOn is the scope of task of stored, the plan of issue's run, which the caller read and which
// is not nil, whatever its count of tasks (scopeOfRow). False where the plan holds no such task;
// an error where the task's line is no walk of this release (walkOfTask).
func scopeOn(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool, error) {
	row, ok := stored.TaskOf(task)
	if !ok {
		return TaskScope{}, false, nil
	}
	merging, _ := stored.MergingTask()
	s, err := scopeOfRow(issue, stored, row, merging)
	return s, err == nil, err
}

// scopeOfRow is the scope of row, a task of stored, the plan of issue's run, whose task that
// merges is merging (record.StoredPlan.MergingTask), "" for none: the task's walk (walkOfTask), and
// the copy of issue named for the task (record.Issue.ViewTask), standing where the task stands
// (scopeStanding). A task whose line is no walk of this release is an error (walkOfTask).
func scopeOfRow(issue record.Issue, stored *record.StoredPlan, row record.PlanTask, merging string) (TaskScope, error) {
	w, err := walkOfTask(issue.Key, stored, row, merging)
	if err != nil {
		return TaskScope{}, err
	}
	issue.Phase, issue.Hold = scopeStanding(issue, w, stored)
	issue.ViewTask = row.Task
	return TaskScope{issue: issue, walk: w, plan: stored}, nil
}

// scopeStanding is where the copy of issue read for w's task, of stored, stands: the task's own
// phase and hold (taskStanding), with three readings of the issue's own standing kept over it.
//   - A running task whose issue stands at that task's phase (issueStandsAt) stands where the
//     issue does: held, with the issue's hold, where the release before wrote a hold on the issue
//     alone beside its running task, which record.RunningOf reads as that step held; and in
//     awaiting_children where the issue waits there holding the start of that phase of that task
//     (heldStartOf), its task at the place of that start (awaitChildren). Where the tasks hold
//     starts of their own, a running task that holds none stands at its own place while its issue
//     waits on another task's start.
//   - A root that waits on a person before its first step stands in awaiting_person over the
//     admitted of a task at no act.
//   - A task waiting at no act while no other task of the plan has started stands where the issue
//     stands: plan rows written while the issue already stood in a step, before any move named a
//     place (Walk.placeIn reads such a task so). A task that waits while another task has run,
//     done among them, stands at admitted, so no step of it stands before its start: no run of it
//     is opened (OpenUncountedRuns) or ended before its first step.
//
// A held or stopped task stands in its own hold (record.TaskStanding), whatever the issue's.
func scopeStanding(issue record.Issue, w Walk, stored *record.StoredPlan) (phase.Phase, *record.Hold) {
	at, hold := taskStanding(w)
	switch {
	case w.State == record.TaskRunning && issueStandsAt(issue, w, stored) == at:
		return issue.Phase, issue.Hold
	case at == phase.Admitted && issue.Phase == phase.AwaitingPerson:
		return issue.Phase, issue.Hold
	case w.State == record.TaskWaiting && w.Place.Kind == "" && !otherTaskStarted(stored, w.Task):
		return issue.Phase, issue.Hold
	}
	return at, hold
}

// issueStandsAt is the phase of the step issue stands at for w's task, of stored: where it is held,
// the phase the hold is from (record.StandsAt), and where it waits in awaiting_children, the phase
// of the start the wait holds of that task (heldStartOf), where the task stands (awaitChildren), ""
// for a task whose start it holds none of.
func issueStandsAt(issue record.Issue, w Walk, stored *record.StoredPlan) phase.Phase {
	if issue.Phase == phase.AwaitingChildren && issue.ChildrenWait != nil {
		return heldStartOf(issue, w, stored)
	}
	return record.StandsAt(issue)
}

// heldStartOf is the phase of the start that issue's wait on its children holds of w's task, of
// stored, the plan of issue's run, which the caller read: the task's own start (Walk.HeldStart),
// "" for a task that holds none, where the plan's tasks hold starts of their own
// (record.StoredPlan.HoldsStarts), which a parent of several tasks writes (waitsByTask); and the
// issue's start (record.ChildrenWait.Start) where none does, which is the wait of a plan of one task
// and a wait the release before wrote. issue waits in awaiting_children.
func heldStartOf(issue record.Issue, w Walk, stored *record.StoredPlan) phase.Phase {
	if stored.HoldsStarts() {
		return w.HeldStart.Start
	}
	return issue.ChildrenWait.Start
}

// otherTaskStarted says whether a task of stored other than task has left its wait: running,
// held, stopped, done or left.
func otherTaskStarted(stored *record.StoredPlan, task string) bool {
	return slices.ContainsFunc(stored.Tasks, func(row record.PlanTask) bool {
		return row.Task != task && row.State != record.TaskWaiting
	})
}

// noPlanScope is the scope of a run with no plan rows: the issue itself, walking today's line as
// the task default (todaysWalk). It is the one adapter of such a run, which reads no plan: a run
// that started with no plan rows, a generation not started, and a run resumed after a rollback.
func noPlanScope(issue record.Issue) TaskScope {
	issue.ViewTask = ""
	return TaskScope{issue: issue, walk: todaysWalk()}
}

// scopesOn is the scope of each task of stored, the plan of issue's run, in task id order
// (scopeOfRow, on the task that merges read once, as walksOf reads it), and the one scope
// noPlanScope makes where stored is nil. A plan any one of whose tasks is no walk of this release
// is an error (walkOfTask), so a reader of every task reads none of such a plan.
func scopesOn(issue record.Issue, stored *record.StoredPlan) ([]TaskScope, error) {
	if stored == nil {
		return []TaskScope{noPlanScope(issue)}, nil
	}
	merging, _ := stored.MergingTask()
	scopes := make([]TaskScope, len(stored.Tasks))
	for at, row := range stored.Tasks {
		s, err := scopeOfRow(issue, stored, row, merging)
		if err != nil {
			return nil, err
		}
		scopes[at] = s
	}
	return scopes, nil
}

// scopeOrNoPlan is the scope of task of stored, the plan of issue's run at the generation issue
// names, which the caller read: noPlanScope where stored is nil, whatever task is named; false
// where the plan holds no such task, and an error where the task is no walk (scopeOn).
func scopeOrNoPlan(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, bool, error) {
	if stored == nil {
		return noPlanScope(issue), true, nil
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
	s, ok, err := scopeOrNoPlan(issue, stored, task)
	if err != nil {
		return TaskScope{}, err
	}
	if !ok {
		return s, fmt.Errorf("read %s at generation %d for task %s: its plan holds no such task", issue.Key, issue.Generation, task)
	}
	return s, nil
}

// scopes is the scope of each task of issue's run, in task id order, read in tx (scopesOn): a
// reader that reads every step of the issue reads each of them.
func (e *Engine) scopes(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return scopesOn(issue, stored)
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
	return mergingScopeOn(issue, stored)
}

// mergingScopeOn is mergingScope on stored, the plan of issue's run, which the caller read and
// which is not nil.
func mergingScopeOn(issue record.Issue, stored *record.StoredPlan) (TaskScope, error) {
	task, ok := stored.MergingTask()
	if !ok {
		return TaskScope{}, fmt.Errorf("read %s at generation %d: its plan of %d tasks holds no one task that merges", issue.Key, issue.Generation, len(stored.Tasks))
	}
	s, on, err := scopeOn(issue, stored, task)
	if err != nil || on {
		return s, err
	}
	return TaskScope{}, fmt.Errorf("read %s at generation %d: its plan of %d tasks holds no one task that merges", issue.Key, issue.Generation, len(stored.Tasks))
}

// standingScope is the scope of the task of issue's run whose copy stands where issue stands (its
// phase), the first in task id order, else the task that merges (mergingScopeOn), read in tx: the
// scope a reader of the step issue itself stands in reads where nothing names a task, as the
// admission pass's stop of a parent for its children (StopForChildren) and the return out of
// awaiting_children (ReturnFromChildren) do, and the line a reader outside the engine names
// (LineOf). A run with no plan rows is its issue (noPlanScope).
func (e *Engine) standingScope(ctx context.Context, tx pgx.Tx, issue record.Issue) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	return standingScopeOn(issue, stored)
}

// standingScopeOn is standingScope on stored, the plan of issue's run, which the caller read: the
// first task that stands at issue's phase (actScopeOn), else the task that merges; noPlanScope
// where stored is nil.
func standingScopeOn(issue record.Issue, stored *record.StoredPlan) (TaskScope, error) {
	if stored == nil {
		return noPlanScope(issue), nil
	}
	if s, ok, err := actScopeOn(issue, stored, issue.Phase); err != nil || ok {
		return s, err
	}
	return mergingScopeOn(issue, stored)
}

// pullRequestScope is the scope a fact of pr, a pull request of issue, is read on: the task whose
// branch pr is on (record.StoredPlan.TaskOfBranch, the rule every read of a pull request's task
// reads by, record.PullRequest.Task), else the task that merges (mergingScopeOn), whose pull request
// is the issue's own where no one task holds the branch. A run with no plan rows is its issue,
// whatever branch the pull request is on.
func (e *Engine) pullRequestScope(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	if task, ok := stored.TaskOfBranch(issue.Key, pr.Branch); ok {
		if s, ok, err := scopeOn(issue, stored, task); err != nil || ok {
			return s, err
		}
	}
	return mergingScopeOn(issue, stored)
}

// issueOfPullRequest is the issue pr is recorded for, read on pr's scope (pullRequestScope): what
// each handler of a fact of the pull request acts on. ok is false where the record holds no such
// issue.
func (e *Engine) issueOfPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (TaskScope, bool, error) {
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return TaskScope{}, false, err
	}
	s, err := e.pullRequestScope(ctx, tx, *issue, pr)
	return s, err == nil, err
}

// scopeOfStep is the scope a reader that weighs or gives step its work reads, read in tx from its
// run's plan rows (scopeOfStepOn). It is the one read of each reader that gives one step its work:
// the boot's resume (suspendedPhaseOwners) and the silence repair (phaseWorkerRecord). The ready
// of a claim (readyWorkerTask) takes its scope from scopeOfStepOn, on the plan its fact read once
// for the ask and the hold too (claimReady).
func (e *Engine) scopeOfStep(ctx context.Context, tx pgx.Tx, issue record.Issue, step record.RunningStep) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return TaskScope{}, err
	}
	return scopeOfStepOn(issue, stored, step)
}

// scopeOfStepOn is scopeOfStep on stored, the plan of issue's run, which the caller read: the scope
// of step's task on the issue standing at the phase step runs as (IssueAtStep, scopeOrNoPlan), so a
// walk of it and the resume composed on it (ResumeTask) are that task's; for a run with no plan
// rows that issue itself. What the reader queues for the step names the step's phase, so two steps
// of one issue at two phases are two starts rather than one start of the issue's phase.
func scopeOfStepOn(issue record.Issue, stored *record.StoredPlan, step record.RunningStep) (TaskScope, error) {
	issue = IssueAtStep(issue, step)
	s, ok, err := scopeOrNoPlan(issue, stored, step.Task)
	if err != nil {
		return TaskScope{}, err
	}
	if !ok {
		return TaskScope{}, fmt.Errorf("read %s at generation %d for the step of task %s: its plan holds no such task", issue.Key, issue.Generation, step.Task)
	}
	return s, nil
}

// scopeOfAgent is the scope of the task whose step a fact of role's claim, token, is of
// (intake.ClaimFailed, intake.RestartPhase). Where claims go by task (claimsByTask: a plan of
// several tasks) it is the task whose step the claim's agent runs (record.Issue.StepOfAgent, the
// agent read as factAgent reads it, a held step among them), else the first held or stopped task,
// in task id order, whose step of role is that claim's (taskWorker), since a stopped task's step is
// no running step. Everywhere else, and where no task's step is the claim's, it is the task
// scopeOfRoleOn reads by role, on the plan read here. A run with no plan rows is its issue.
func (e *Engine) scopeOfAgent(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	if claimsByTask(stored) {
		if step, ok := issue.StepOfAgent(factAgent(role, token)); ok {
			if s, ok, err := scopeOn(issue, stored, step.Task); err != nil || ok {
				return s, err
			}
		}
		if want := factClaim(issue, role, token); want != "" {
			scopes, err := scopesOn(issue, stored)
			if err != nil {
				return TaskScope{}, err
			}
			for _, s := range scopes {
				if s.walk.State != record.TaskHeld && s.walk.State != record.TaskStopped {
					continue
				}
				if worker, ok, err := taskWorker(s.issue, stored, role); err != nil || ok && worker == want {
					return s, err
				}
			}
		}
	}
	return scopeOfRoleOn(issue, stored, role)
}

// scopeOfRoleOn is the scope of the task whose step a fact of role is of, read by role on stored,
// the plan of issue's run, which the caller read and which is not nil: the task of the first
// running step of role (record.Issue.Running, a held step among them, in task id order), else the
// first held or stopped task whose step at its place is role's (Walk.endingRole), since a stopped
// task's step is no running step. Where role runs no step of the plan and stands at no held or
// stopped one, the fact is read on the task that stands where the issue stands (standingScopeOn),
// whose phase the role works or not. It is scopeOfAgent's reading of a plan of one task, and of a
// claim no task's step of a plan of several is.
func scopeOfRoleOn(issue record.Issue, stored *record.StoredPlan, role claim.Role) (TaskScope, error) {
	for _, step := range issue.Running {
		if step.Role == role {
			return scopeOrStanding(issue, stored, step.Task)
		}
	}
	scopes, err := scopesOn(issue, stored)
	if err != nil {
		return TaskScope{}, err
	}
	for _, s := range scopes {
		if (s.walk.State == record.TaskHeld || s.walk.State == record.TaskStopped) && s.walk.endingRole(s.issue.Phase) == role {
			return s, nil
		}
	}
	return standingScopeOn(issue, stored)
}

// scopeOrStanding is the scope of task of stored, the plan of issue's run, which the caller read
// and which is not nil (scopeOn), else, where the plan holds no such task, the scope of the task
// that stands where issue stands (standingScopeOn).
func scopeOrStanding(issue record.Issue, stored *record.StoredPlan, task string) (TaskScope, error) {
	if s, ok, err := scopeOn(issue, stored, task); err != nil || ok {
		return s, err
	}
	return standingScopeOn(issue, stored)
}

// tokenAgent is the agent whose claim token is token (claim.Token.Cut), "" for a token that names
// none.
func tokenAgent(token claim.Token) claim.Agent {
	_, agent, _ := token.Cut()
	return agent
}

// factAgent is the agent a fact of role's claim token is of: the agent token names (tokenAgent),
// and role's own where it names none, the agent of a step with no agent of its own (as every step
// of a run with no plan rows is, record.RunningOf): a fact built without its claim is of the role's
// own.
func factAgent(role claim.Role, token claim.Token) claim.Agent {
	if agent := tokenAgent(token); agent != "" {
		return agent
	}
	return claim.Agent(role)
}

// factClaim is the claim a fact of role's claim token is of on issue, as a phases row and a step's
// start name it (Engine.stepWorker): token where it names an agent, and role's own token
// (claim.NewToken) where it names none, as factAgent reads it; none where issue names no claims
// (recordsSteps) or role is no role, which claim.NewToken refuses.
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

// completionScope is the scope a completion (fact, intake.HandoffComplete) is read on: the task of
// the step the claim's agent runs now (record.Issue.StepOfAgent), else the task of the latest
// phases row that names the claim (a completion of a step the task has left), the claim and its
// agent read as factClaim and factAgent read them, else the plan's task that merges
// (mergingScopeOn), whose step the completion's own refusals then judge (a claim of the role that
// works no step of it, HANDOFF_NOT_THE_STEPS_WORKER). ok is false where none of them is a task of
// the plan: the completion is of no step. A run with no plan rows is its issue.
func (e *Engine) completionScope(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.HandoffComplete) (TaskScope, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err == nil, err
	}
	if step, ok := issue.StepOfAgent(factAgent(fact.Role, fact.Claim)); ok {
		return scopeOn(issue, stored, step.Task)
	}
	if token := factClaim(issue, fact.Role, fact.Claim); token != "" {
		rows, err := e.store.Phases(ctx, tx, issue.Key)
		if err != nil {
			return TaskScope{}, false, err
		}
		task, latest := "", int64(0)
		for _, row := range rows {
			if row.Claim == token && row.StepTask != "" && row.Entry > latest {
				task, latest = row.StepTask, row.Entry
			}
		}
		if task != "" {
			return scopeOn(issue, stored, task)
		}
	}
	// A plan with no one task that merges reads the completion as of no step; a task that is no
	// walk of this release is an error (scopeOn).
	merging, merges := stored.MergingTask()
	if !merges {
		return TaskScope{}, false, nil
	}
	return scopeOn(issue, stored, merging)
}

// actScope is the scope an owner's call on the act at answers is read on (sign_off and the
// architect's move back, at accepting): the task that stands at at, the first in task id order. With
// none there ok is false: the issue stands at another act, and each call refuses it with the
// issue's own phase. A run with no plan rows is its issue, which stands at at only where its own
// phase is at.
func (e *Engine) actScope(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase) (TaskScope, bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err == nil && issue.Phase == at, err
	}
	return actScopeOn(issue, stored, at)
}

// actScopeOn is actScope on stored, the plan of issue's run, which the caller read and which is
// not nil; an error where a task of it is no walk of this release (scopesOn).
func actScopeOn(issue record.Issue, stored *record.StoredPlan, at phase.Phase) (TaskScope, bool, error) {
	scopes, err := scopesOn(issue, stored)
	if err != nil {
		return TaskScope{}, false, err
	}
	for _, s := range scopes {
		if s.issue.Phase == at {
			return s, true, nil
		}
	}
	return TaskScope{}, false, nil
}

// backwardScope is the scope a move back (fact) is read on: the owner's, at accepting, on the task
// that stands there (actScopeOn, on the plan read here); a phase worker's on the task of the step
// its claim's agent runs, else the plan's task that merges (mergingScopeOn). The owner's move
// while no task stands at accepting is read on the issue's own phase, which the table's guard
// refuses. A run with no plan rows is its issue.
func (e *Engine) backwardScope(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.BackwardMove) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	if fact.Requester == claim.RoleArchitect {
		if s, ok, err := actScopeOn(issue, stored, phase.Accepting); err != nil || ok {
			return s, err
		}
	} else if step, ok := issue.StepOfAgent(tokenAgent(fact.By)); ok {
		if s, ok, err := scopeOn(issue, stored, step.Task); err != nil || ok {
			return s, err
		}
	}
	return mergingScopeOn(issue, stored)
}

// heldScopes is the scope of each held task an owner's decision on a hold is of
// (retryOrEscalate): each held task of the plan, in task id order; and with none held, the first
// stopped task, whose hold its stop is (planHoldRefusal refuses its release). A task stands held
// where its copy does (scopeStanding, standsHeld): a held task, and a running task whose issue the
// release before held from its phase. With no task held or stopped there is none, and the decision
// changes nothing. A run with no plan rows is its issue where that issue stands held. A plan of one
// task holds its one task or none, so the decision on its issue is of that one hold.
func (e *Engine) heldScopes(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		if !standsHeld(issue) {
			return nil, nil
		}
		return []TaskScope{noPlanScope(issue)}, nil
	}
	scopes, err := scopesOn(issue, stored)
	if err != nil {
		return nil, err
	}
	var held, stopped []TaskScope
	for _, s := range scopes {
		switch {
		case !standsHeld(s.issue):
		case s.walk.State == record.TaskStopped:
			stopped = append(stopped, s)
		default:
			held = append(held, s)
		}
	}
	if len(held) == 0 && len(stopped) > 0 {
		return stopped[:1], nil
	}
	return held, nil
}

// standsHeld says whether issue, or a copy of it read for one task, stands held: in the phase held,
// with the hold it stands in.
func standsHeld(issue record.Issue) bool {
	return issue.Phase == phase.Held && issue.Hold != nil
}

// scopeAgain is s read again from the record in tx: the issue as it stands now and the scope of s's
// task on it (scopeOf), for a writer that acts on several tasks of one issue in one transaction
// (retryOrEscalate, releaseHeldRoot), whose write for one task moved the
// issue the copy of the next was read from.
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

// scopePullRequest is the pull request of s's task, read whole (record.Store.PullRequestOfTask):
// the row on the branch s's task holds (record.PullRequest.Task, pullRequestTask), nil where it has
// none.
func (e *Engine) scopePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope) (*record.PullRequest, error) {
	return e.store.PullRequestOfTask(ctx, tx, s.issue.Key, s.pullRequestTask())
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

// PromotedScope is the scope a re-admitted tree's promotion starts role on (admit's
// startMidPhaseMembers): the scope of the task whose step role works among the steps that take
// work (OpenStepsOf, the first in task id order, as the promotion takes each role once), else the
// plan's task that merges. The promotion starts the role (StartPromotedWorker) on it, and
// admission's repair of a slot whose worker has no task
// sends that worker its owed entry on it (admit's resumeSlottedWorkers, SendOwedEntry). A run with
// no plan rows is its issue.
func (e *Engine) PromotedScope(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (TaskScope, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return noPlanScope(issue), err
	}
	open := OpenStepsOf(issue)
	if at := slices.IndexFunc(open, func(step record.RunningStep) bool { return step.Role == role }); at >= 0 {
		if s, ok, err := scopeOn(issue, stored, open[at].Task); err != nil || ok {
			return s, err
		}
	}
	return mergingScopeOn(issue, stored)
}

// putScope is the one writer of the issue a step handler acts on: it writes the issue s's copy
// was read from where its tasks put it, and answers the issue as written. A run with no plan rows
// is written as given. A run with plan rows stands where its tasks put it (derivedStanding, over
// the plan read again in tx, which holds every write of s's task the caller made before), whatever
// the plan's count of tasks: a root that waits on a person before its first step stands in
// awaiting_person over the admitted its tasks derive, a parent that waits on its open Dispatch
// children stands in awaiting_children over the phase of the start it holds, and a hold the release
// before wrote on the issue alone beside s's running task stands (heldBefore). Every writer that
// holds or stops s's task sets that state on s's walk before it calls, so no other hold of the copy
// outlives the derivation.
//
// Where the issue stands where s's copy stands, which is every write of an issue whose plan holds
// one task, the caller's own status and run mark are written as given; where its tasks put it
// elsewhere, it takes the Dispatch status of that phase where it has one and the issue shows
// another, and the run's mark (record.Issue.TakenBack) where that phase carries a run. s's copy
// keeps standing where its task stands, takes the status and the mark the write gave the issue,
// and its plan is the one read.
func (e *Engine) putScope(ctx context.Context, tx pgx.Tx, s *TaskScope) (record.Issue, error) {
	at, hold, stored, err := e.tasksStanding(ctx, tx, *s)
	if err != nil {
		return record.Issue{}, err
	}
	return e.putStanding(ctx, tx, s, at, hold, stored)
}

// putStanding is putScope's write of the issue once its standing is read (tasksStanding): at and
// hold where its tasks put it, and stored the plan they were read from. A caller that writes a
// status of its own from that standing before the write (arrive) reads it once and hands it here,
// so the write reads the plan no second time.
func (e *Engine) putStanding(ctx context.Context, tx pgx.Tx, s *TaskScope, at phase.Phase, hold *record.Hold, stored *record.StoredPlan) (record.Issue, error) {
	written := s.issue
	written.ViewTask = ""
	if s.plan == nil {
		return written, e.store.PutIssue(ctx, tx, written)
	}
	written.Phase, written.Hold = at, hold
	if written.Phase != s.issue.Phase {
		if status := PhaseStatus(written.Phase); status != "" && status != written.Status {
			if err := e.status(ctx, tx, written, status, ""); err != nil {
				return record.Issue{}, err
			}
			written.Status = status
		}
		if written.CarriesRun() {
			written.TakenBack = true
		}
	}
	if err := e.store.PutIssue(ctx, tx, written); err != nil {
		return record.Issue{}, err
	}
	s.issue.Status, s.issue.TakenBack, s.plan = written.Status, written.TakenBack, stored
	return written, nil
}

// tasksStanding is where the issue s's copy was read from stands for its tasks as tx holds them now
// (derivedStanding, over the plan read again, which holds every write of a task the caller made
// before), with that plan: the phase and the hold putScope writes it in. A run with no plan rows
// stands where its copy does, with no plan. The return out of awaiting_children
// (ReturnFromChildren) and the move of a task (arrive) read it before their write, for the one
// status of the phase its tasks put the issue in.
func (e *Engine) tasksStanding(ctx context.Context, tx pgx.Tx, s TaskScope) (phase.Phase, *record.Hold, *record.StoredPlan, error) {
	if s.plan == nil {
		return s.issue.Phase, s.issue.Hold, nil, nil
	}
	stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return "", nil, nil, err
	}
	if stored == nil {
		return "", nil, nil, fmt.Errorf("put %s at generation %d: its plan rows are gone", s.issue.Key, s.issue.Generation)
	}
	at, hold, err := tasksStandingOn(s, stored)
	if err != nil {
		return "", nil, nil, err
	}
	return at, hold, stored, nil
}

// tasksStandingOn is tasksStanding on stored, the plan of s's run, which is not nil and which the
// caller read after its last write of a task (awaitChildren, on the plan heldWait read), so no plan
// is read again. A task of it that is no walk of this release is an error (walksOf).
func tasksStandingOn(s TaskScope, stored *record.StoredPlan) (phase.Phase, *record.Hold, error) {
	walks, err := walksOf(s.issue.Key, stored)
	if err != nil {
		return "", nil, err
	}
	at, hold := derivedStanding(s.issue, walks, heldBefore(s))
	return at, hold, nil
}

// derivedStanding is where an issue standing as issue stands for its tasks, the walk of each
// (issuePhaseOfTasks), with three readings of the issue's own standing kept over it: a root that
// waits on a person before its first step stands in awaiting_person over admitted; a parent that
// waits on its open Dispatch children stands in awaiting_children, whatever phase its other tasks
// stand at, where a running task stands at the start the wait holds of it (startHeldAt,
// awaitChildren): its own start (Walk.HeldStart) where the tasks hold starts of their own, which a
// parent of several tasks writes (waitsByTask), and otherwise the issue's
// (record.ChildrenWait.Start, runsAt), which a plan of one task keeps alone; and, where keepsHold
// says issue's hold is one the release before wrote on the issue alone beside its running task
// (heldBefore, heldBeforeOver), that hold stands where the tasks derive none and put the issue in
// the phase it is from.
//
// The wait is kept where any running task stands at its start, not only where that start is the
// phase the tasks derive, the first of them in today's order: a parent of several tasks waits
// holding the start of the task the child holds, which can stand after another task's. A task's
// own start is read whatever the copy issue is, which stands where the task it was read for
// stands: a write of another task while the parent waits keeps the parent in awaiting_children.
// Of a plan of one task the running task is the one the issue derives, so its wait is kept exactly
// where its start is that phase.
func derivedStanding(issue record.Issue, tasks []Walk, keepsHold bool) (phase.Phase, *record.Hold) {
	at, hold := issuePhaseOfTasks(tasks)
	switch {
	case at == phase.Admitted && issue.Phase == phase.AwaitingPerson:
		return issue.Phase, nil
	case startHeldAt(tasks):
		return phase.AwaitingChildren, nil
	case issue.Phase == phase.AwaitingChildren && issue.ChildrenWait != nil && runsAt(tasks, issue.ChildrenWait.Start):
		return issue.Phase, nil
	case keepsHold && hold == nil && issue.Phase == phase.Held && issue.Hold != nil && issue.Hold.From == at:
		return issue.Phase, issue.Hold
	}
	return at, hold
}

// startHeldAt says whether a task of tasks runs at the start that its issue's wait on children
// holds of it (Walk.HeldStart): its state is running, and its place stands in the phase of that
// start, where the move into awaiting_children put it (awaitChildren).
func startHeldAt(tasks []Walk) bool {
	return slices.ContainsFunc(tasks, func(w Walk) bool {
		at, _ := taskStanding(w)
		return w.State == record.TaskRunning && w.HeldStart.Start != "" && w.HeldStart.Start == at
	})
}

// runsAt says whether a task of tasks runs at the phase p: its state is running, and its place
// stands in p (taskStanding). A running task leaves its issue no hold (issuePhaseOfTasks).
func runsAt(tasks []Walk, p phase.Phase) bool {
	return slices.ContainsFunc(tasks, func(w Walk) bool {
		at, _ := taskStanding(w)
		return w.State == record.TaskRunning && at == p
	})
}

// heldBefore says whether s's copy holds a hold the release before wrote on the issue alone beside
// s's task, which the store holds running (scopeStanding's first reading): s's task runs, and the
// copy is held from that task's own phase. A hold of s's task itself holds or stops the task
// (record.Store.HoldTask, StopTask), and its writer sets that state on s's walk, so a stop of one
// task holds the issue only where no other task runs.
func heldBefore(s TaskScope) bool {
	at, _ := taskStanding(s.walk)
	return s.walk.State == record.TaskRunning && s.issue.Phase == phase.Held && s.issue.Hold != nil && s.issue.Hold.From == at
}

// heldBeforeOver says whether a hold of an issue whose tasks are tasks can be one the release
// before wrote on the issue alone, for a write of the issue itself (WriteIssue), which holds no
// task of its own: a task runs, and no task is held or stopped, so the phase the hold is from is a
// running task's.
func heldBeforeOver(tasks []Walk) bool {
	running := false
	for _, w := range tasks {
		switch w.State {
		case record.TaskHeld, record.TaskStopped:
			return false
		case record.TaskRunning:
			running = true
		}
	}
	return running
}

// holdTask holds s's task at its place for reason (record.Store.HoldTask), for a run with plan
// rows whatever the plan's count of tasks, and sets that state on s's walk, which putScope's
// derivation reads: every hold of a step is written on its task row, so the issue's hold is derived
// from its tasks. A run with no plan rows has no task row to hold.
func (e *Engine) holdTask(ctx context.Context, tx pgx.Tx, s *TaskScope, reason record.HoldReason) error {
	if !s.walk.Stored {
		return nil
	}
	if err := e.store.HoldTask(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, reason); err != nil {
		return err
	}
	s.walk.State, s.walk.HoldReason = record.TaskHeld, reason
	return nil
}

// releaseTask writes s's task running again at its place with no hold reason
// (record.Store.ReleaseTask) where it is held, and sets that state on s's walk: the scope's release
// of its own held task, which the retry of a held step makes before it writes the issue
// (retryPhase), so a retry releases the task it is of and no other. A task that is not held, and a
// run with no plan rows, have nothing to release. The writes that end an issue's hold with no task
// of their own release each held task of the issue (ReleaseHeldTasks).
func (e *Engine) releaseTask(ctx context.Context, tx pgx.Tx, s *TaskScope) error {
	if !s.walk.Stored || s.walk.State != record.TaskHeld {
		return nil
	}
	if err := e.store.ReleaseTask(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task); err != nil {
		return err
	}
	s.walk.State, s.walk.HoldReason = record.TaskRunning, ""
	return nil
}
