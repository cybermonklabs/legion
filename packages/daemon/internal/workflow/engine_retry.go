package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
// (PHASE_NOT_RESTARTED), a parent held before its retro (HELD_FOR_CHILDREN), a lingering tree
// (TREE_LINGERING), and a retry of one claim where another works the step now (PHASE_NOT_RESTARTED).
// A task held by a failure is no restart's: the operator's retry of it is the architect's retry of
// its hold (api's restartWorkedPhase, intake.RetryOrEscalate). An issue the record does not hold
// changes nothing.
func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	retry := coreworkflow.Retry{Role: string(fact.Role), Claim: string(fact.Claim), Fresh: fact.FreshSession, Reason: operatorRetryReason}
	if fact.Claim != "" {
		run, err := e.retryTarget(ctx, tx, *issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		if run.Ref.Kind() != "" {
			if run.Role != fact.Role {
				return refused("PHASE_NOT_RESTARTED", fmt.Sprintf("the claim %s of %s runs the %s's step, not the %s's, so nothing restarted it",
					run.Claim, issue.Key, run.Role, fact.Role)), nil
			}
			retry.Task = run.Ref.Task().String()
			retry.Generation, retry.Place, retry.Entry = int64(run.Ref.Generation()), int64(run.Ref.Position()), run.Entry.Entry
		}
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewRetry(0, retry))
}

// retryTarget uses the claim's current run, not the highest role entry or the issue's display phase.
func (e *Engine) retryTarget(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token) (record.Run, error) {
	current, found, err := e.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
	if err != nil || !found || current.Ref.Kind() != record.PlaceStep || current.Entry.Entry <= 0 {
		return record.Run{}, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return record.Run{}, err
	}
	task, _ := stored.TaskOf(current.Ref.Task().String())
	if current.Mark != record.RunOpen || !slices.Contains(task.JoinReported, current.Ref.Position()) {
		return current, nil
	}

	// A reported member can still have an open row while its sibling runs. The core refuses
	// that exact member unless there is one unreported live step for this claim instead.
	open, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return record.Run{}, err
	}
	var picked record.Run
	for _, candidate := range open {
		if candidate.Ref.Generation() != issue.Generation || candidate.Claim != token || candidate.Role != role ||
			!currentRetryStep(stored, candidate) {
			continue
		}
		if picked.Ref.Kind() != "" {
			return current, nil
		}
		picked = candidate
	}
	if picked.Ref.Kind() != "" {
		return picked, nil
	}
	return current, nil
}

func currentRetryStep(stored *record.StoredPlan, run record.Run) bool {
	task, ok := stored.TaskOf(run.Ref.Task().String())
	if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitNone ||
		run.Ref.Kind() != record.PlaceStep || run.Entry.Entry <= 0 || slices.Contains(task.JoinReported, run.Ref.Position()) {
		return false
	}
	at := record.TaskPlace{Kind: record.PlaceStep, Position: run.Ref.Position()}
	walk := Walk{Stored: true, Steps: stored.Steps[task.Task]}
	return record.PlaceRoleAt(walk.Steps, at) == run.Role &&
		(at == task.Place || at.Position > task.Place.Position && walk.joinOf(at) == task.Place)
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
