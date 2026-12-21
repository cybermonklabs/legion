package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const operatorRetryReason = "the operator retried this phase's worker"

// restartPhase asks the workflow core to retry the claim's existing entry. A genuine wait or
// a lingering tree still prevents a restart, and a refused retry does not change its session.
func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	retry := coreworkflow.Retry{Role: string(fact.Role), Claim: string(fact.Claim), Fresh: fact.FreshSession, Reason: operatorRetryReason}
	if fact.Claim != "" {
		run, err := e.joinedRetryTarget(ctx, tx, *issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		if run.Ref.Kind() != "" {
			retry.Task = run.Ref.Task().String()
			retry.Generation, retry.Place, retry.Entry = int64(run.Ref.Generation()), int64(run.Ref.Position()), run.Entry.Entry
		}
	}
	return e.coreEvents.Request(ctx, tx, issue.Key, "", coreworkflow.NewRetry(0, retry))
}

// joinedRetryTarget binds a named claim's request to a recorded joined entry in this transaction.
// The core decides whether that run still stands; the adapter does not substitute the lead's run.
func (e *Engine) joinedRetryTarget(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token) (record.Run, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return record.Run{}, err
	}
	merging, _ := stored.MergingTask()
	var picked record.Run
	for _, task := range stored.Tasks {
		s := scopeOfTask(issue, stored, task, merging)
		lead := s.walk.Place
		if !s.walk.joins() && s.walk.joinOf(lead) == lead {
			continue
		}
		for _, at := range s.walk.joinAt(lead) {
			place := record.TaskPlace{Kind: record.PlaceStep, Position: at}
			if record.PlaceRoleAt(s.walk.Steps, place) != role {
				continue
			}
			run, ok, err := e.store.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.Task))
			if err != nil {
				return record.Run{}, err
			}
			if ok && run.Ref.Generation() == issue.Generation && run.Role == role && run.Claim == token &&
				(picked.Ref.Kind() == "" || run.Entry.Entry > picked.Entry.Entry) {
				picked = run
			}
		}
	}
	return picked, nil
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
