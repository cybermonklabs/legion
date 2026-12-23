package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const operatorRetryReason = "the operator retried this phase's worker"

// restartPhase is the operator's retry of a phase worker through `legion claims retry` (api's
// restartWorkedPhase), of a claim that failed or that an operator stopped, which the workflow core
// judges and applies through its retry event. For a running task that does not wait, the core owes
// its entry again or resends the existing owe without raising a new entry. A busy agent's start stays
// held, held again fresh where the retry asks for a fresh session (`--fresh-session`, the owe's
// Fresh, which the start reads). The core refuses a role that does not work the task's step
// (PHASE_NOT_RESTARTED), a lingering tree (TREE_LINGERING), and a retry of one claim where another
// works the step now (PHASE_NOT_RESTARTED). On an issue held for its task's stop
// (record.HoldTaskStopped), the retry of the role whose step the stop ended is refused before the
// core is asked, with the stop's own answer (TASK_STOPPED, intake.RetryOfStoppedTask): a later
// version of the plan, or a person's todo on the root (releaseStoppedRoot), starts the task again,
// and no retry does. The retry is of the task scopeOfRole reads for its role and claim (the task of
// the claim's open run, else of the role's running step, else the first held or stopped task whose
// step at its place is the role's), and is refused where that task is stopped at a step of the
// role. An issue the record does not hold changes nothing.
func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// An issue held for its plan's unrecorded needs is answered by that hold before the core is
	// asked: no task of such a plan merges, the core steps no event of it (workflowcore's
	// Core.Load), and a restart of any role of it would start work the core steps nothing of.
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if sinks, held := record.SinksHold(*issue, stored); held {
		e.logOnCommit(ctx, sinksCallRefusedLine, "call", "restart", "issue", issue.Key, "generation", issue.Generation, "version", stored.Version.Version)
		return intake.Result{Refusal: intake.RetryOfPlanSinksHold(record.PlanSinksHeldCode, record.PlanSinksWords(issue.Key, stored, sinks))}, nil
	}
	if record.HeldFor(*issue, record.HoldTaskStopped) {
		s, err := e.scopeOfRole(ctx, tx, *issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		if planHold(s) && s.walk.endingRole(s.standsAt()) == fact.Role {
			return intake.Result{Refusal: intake.RetryOfStoppedTask(issue.Key, s.walk.Task, s.walk.StoppedReason)}, nil
		}
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewRetry(0, coreworkflow.Retry{Role: string(fact.Role),
		Claim: string(fact.Claim), Fresh: fact.FreshSession, Reason: operatorRetryReason}))
}

// releaseStoppedRoot starts only owner-stopped work when a person moves its root to todo.
func (e *Engine) releaseStoppedRoot(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	ctx = withReadmission(ctx, record.Readmission{Issue: issue.Key, Seq: fact.Seq})
	released, err := e.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, released.Key, released.Generation)
	if err != nil {
		return err
	}
	const reason = "the issue was set to todo while its task was stopped"
	changed := false
	for _, s := range scopesOn(released, stored) {
		if !planHold(s) {
			continue
		}
		if changed {
			if s, err = e.scopeAgain(ctx, tx, s); err != nil {
				return err
			}
			if !planHold(s) {
				continue
			}
		}
		lost, missing := s.walk.lostFrom(1, e.cfg.Deployment)
		switch {
		case missing:
			err = e.keepLostStop(ctx, tx, s, lost, fact)
		case !s.walk.Place.Started():
			err = e.waitForFirstStep(ctx, tx, s, reason)
		default:
			err = e.startAtFirstStep(ctx, tx, s, reason)
		}
		if err != nil {
			return err
		}
		changed = true
	}
	return nil
}
