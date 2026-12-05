package workflow

// step_worker.go is the workflow's one rule of the claim of the worker on a role's step: the agent
// the plan names for the step of the task an issue's copy is read for, where the plan holds several
// tasks (record.ClaimsByTask, taskWorker), and otherwise the claim the role's phases row names
// (record.WorkerClaim, over one read of the rows, stepWorkers, or a read in tx, workerClaim).

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepWorker is the claim of the worker on role's step. An issue whose key names no claim
// (recordsSteps) has no worker. Where issue is the copy read for one task of stored, the plan of its
// run, and claims go by task (record.ClaimsByTask: a plan of several tasks), the worker is the agent
// the plan names for that task's step of role (taskWorker), the role's own claim for a step the
// plan's write gave no name. Otherwise read the worker from workers if the caller already read the
// issue's phases rows in this fact, or from the record in tx otherwise (workerClaim). A caller that
// reads the worker of the issue's role and of no task's step passes no plan.
func (e *Engine) stepWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role,
	workers *stepWorkers) (claim.Token, error) {
	if !recordsSteps(issue) {
		return "", nil
	}
	if token, ok, err := taskWorker(issue, stored, role); err != nil || ok {
		return token, err
	}
	if workers != nil {
		return workers.of(role)
	}
	return e.workerClaim(ctx, tx, issue, role)
}

// workerNamed is the claim a supervise row for the worker on role's step of issue names
// (claimNamed of stepWorker, on stored, the plan of issue's run where the caller holds the copy of
// issue read for one task): none for the role's own token, or if the issue has no worker.
func (e *Engine) workerNamed(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role,
	workers *stepWorkers) (claim.Token, error) {
	worker, err := e.stepWorker(ctx, tx, issue, stored, role, workers)
	if err != nil {
		return "", err
	}
	return claimNamed(issue, role, worker)
}

// viewWorker is the claim of the worker on role's step of the task issue is a copy of
// (record.Issue.ViewTask): stepWorker on the plan of issue's run, read here where issue is read for
// a task, so for a plan of several tasks the agent the plan names for that task's step, else the
// claim role's phases row names. Its readers hold the copy of a task and no plan: the reviewer's
// claim a review-App review is judged by (reviewersClaim) and the reviewer told a round is stuck
// (tellStuckReview, tellStuckMergeState).
func (e *Engine) viewWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (claim.Token, error) {
	var stored *record.StoredPlan
	if issue.ViewTask != "" && recordsSteps(issue) {
		var err error
		if stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return "", err
		}
	}
	return e.stepWorker(ctx, tx, issue, stored, role, nil)
}

// claimWorks is whether the claim a fact of role on issue names (claimOf: named, else the role's
// own token) is the claim of the worker on role's step (stepWorker, read in tx; on stored, the plan
// of issue's run, where issue is the copy read for one task, so for a plan of several tasks the
// agent of that task's step): a fact of another claim of the role, two of which an issue can hold,
// is no fact of the step's worker.
func (e *Engine) claimWorks(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, role claim.Role,
	named claim.Token) (bool, error) {
	of, err := claimOf(issue, role, named)
	if err != nil {
		return false, err
	}
	worker, err := e.stepWorker(ctx, tx, issue, stored, role, nil)
	return err == nil && worker == of, err
}

// taskWorker is the claim of the agent stored, the plan of issue's run, names for role's step of
// the task issue is a copy of (record.Issue.ViewTask, scopeOfRow) where claims go by task
// (record.PlanAgentClaim, as a token of issue's project): for a step the plan's write gave no name
// (record.NameAgents), the role's own claim, which that step's entry records (Engine.enter). ok is
// false where the role's phases row is read instead (Engine.stepWorker): a plan of one task, a run
// with no plan rows, a copy read for no task, an issue whose key names no claim (recordsSteps), a
// task with no step of role - its retro and its merge among them - and a step of the key owner,
// whose agent is the owner of the issue's acceptance.
func taskWorker(issue record.Issue, stored *record.StoredPlan, role claim.Role) (claim.Token, bool, error) {
	if !record.ClaimsByTask(stored) || issue.ViewTask == "" || !recordsSteps(issue) {
		return "", false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", false, err
	}
	return record.PlanAgentClaim(project, issue.Key, stored, issue.ViewTask, role)
}

// taskStepWorker is the claim of the worker on role's step of task of stored, the plan of issue's
// run, for a reader that holds workers, the issue's phases rows: the agent the plan names for that
// step where claims go by task (taskWorker, on the copy of issue read for task), else the claim
// the role's row now names (stepWorkers.of), as every reader of a step's worker reads it
// (Engine.stepWorker).
func taskStepWorker(issue record.Issue, stored *record.StoredPlan, task string, role claim.Role, workers stepWorkers) (claim.Token, error) {
	issue.ViewTask = task
	if token, ok, err := taskWorker(issue, stored, role); err != nil || ok {
		return token, err
	}
	return workers.of(role)
}

// taskOfClaim is the place in stored.Tasks, stored being the plan of issue's run, of the first task
// in task id order that keep admits (nil admits every task) and whose step of role the plan names
// the agent of want for (taskWorker on the copy of issue read for that task), and -1 where none is:
// the task of a claim that runs no step now, read by its agent where claims go by task.
func taskOfClaim(issue record.Issue, stored *record.StoredPlan, role claim.Role, want claim.Token, keep func(at int) bool) (int, error) {
	for at, task := range stored.Tasks {
		if keep != nil && !keep(at) {
			continue
		}
		issue.ViewTask = task.Task
		worker, ok, err := taskWorker(issue, stored, role)
		if err != nil {
			return -1, err
		}
		if ok && worker == want {
			return at, nil
		}
	}
	return -1, nil
}

// workerClaim is the claim of the agent that works role's step of issue now, read from the issue's
// phases rows in tx under issue's project token (record.ReadWorkerClaim over the engine's store):
// what the engine tells a role's worker reaches that agent, a keyed agent on a step of another role
// included. Where the role's row runs no step of the plan, it is the role's own token.
func (e *Engine) workerClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.ReadWorkerClaim(ctx, e.store, tx, project, issue.Key, role)
}

// stepWorkers is one read of an issue's phases rows under its project token, what
// record.WorkerClaim reads of the issue: each reader that asks for the workers of several roles of
// one issue, or for a role's worker and its row, in one fact, reads the rows once under the fact
// lock (the ready of a claim, claimReady, hands its read to each reader of it).
type stepWorkers struct {
	issue   string
	project string
	rows    []record.PhaseRow
}

// workersOf reads issue's phases rows in tx (stepWorkers), failing as record.ReadWorkerClaim fails.
func (e *Engine) workersOf(ctx context.Context, tx pgx.Tx, issue record.Issue) (stepWorkers, error) {
	return readStepWorkers(ctx, e.store, tx, issue)
}

// readStepWorkers is Engine.workersOf through phases, for a reader with no engine (askAgain's
// from the daemon's executor, MergeForwardAskEnded).
func readStepWorkers(ctx context.Context, phases record.PhaseReader, tx pgx.Tx, issue record.Issue) (stepWorkers, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return stepWorkers{}, err
	}
	rows, err := phases.Phases(ctx, tx, issue.Key)
	if err != nil {
		return stepWorkers{}, fmt.Errorf("read the phases rows of %s: %w", issue.Key, err)
	}
	return stepWorkers{issue: issue.Key, project: project, rows: rows}, nil
}

// of is the claim of the worker on role's step (record.WorkerClaim over the rows read).
func (w stepWorkers) of(role claim.Role) (claim.Token, error) {
	return record.WorkerClaim(w.project, w.issue, role, w.rows)
}
