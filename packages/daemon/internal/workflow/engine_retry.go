package workflow

import (
	"context"
	"fmt"
	"strings"

	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/jackc/pgx/v5"
)

const operatorRetryReason = "the operator retried this phase's worker"

func (e *Engine) restartPhase(ctx context.Context, tx pgx.Tx, fact intake.RestartPhase) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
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
	verifies := false
	if released.OwnState == record.IssueVerifying {
		if verifies, err = e.coreEvents.TaskVerifies(ctx, tx, released.Key); err != nil {
			return err
		}
	}
	const reason = "the issue was set to todo while its task was stopped"
	changed := false
	var kept []string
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
		case verifies:
			err = e.keepStopWhileVerifying(ctx, tx, s)
			kept = append(kept, s.walk.Task)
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
	if len(kept) == 0 {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(issue.Status, fact.Status, stoppedWhileVerifying(issue.Key, kept)))
}

func (e *Engine) keepStopWhileVerifying(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	e.logOnCommit(ctx, "workflow: a todo leaves a task stopped while a task of its issue verifies", "issue", s.issue.Key, "tree", s.issue.Tree,
		"task", s.walk.Task)
	_, err := e.putScope(ctx, tx, &s)
	return err
}

func stoppedWhileVerifying(key string, tasks []string) string {
	subject := "task " + tasks[0] + " of " + key + " stays"
	if len(tasks) > 1 {
		subject = "tasks " + strings.Join(tasks, ", ") + " of " + key + " stay"
	}
	return fmt.Sprintf("%s stopped: %s verifies, and no task of it starts at the generation whose work ended", subject, key)
}
