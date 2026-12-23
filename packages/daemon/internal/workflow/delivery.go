package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) deliveryOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, snapshot record.Merge) error {
	run, err := e.store.OpenFlowRunOf(ctx, tx, issue)
	if err != nil || run == nil {
		return err
	}
	judge := func(verdict, reason string) {
		e.logOnCommit(ctx, "flow: delivery judged", "issue", issue.Key, "run", run.ID,
			"pull_request", prName(snapshot.Repo, snapshot.Number), "verdict", verdict, "reason", reason)
	}
	if run.DeliveredAt != nil {
		judge("not-delivered", "run-already-delivered")
		return nil
	}
	own, err := e.store.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if !record.IssueMerged(own) || own.Number != snapshot.Number || !e.sameRepository(own.Repo, snapshot.Repo) {
		judge("not-delivered", "not-the-merging-tasks-own-merge")
		return nil
	}
	retro, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if !ownMergeOfRun(own, issue, retro) {
		judge("not-delivered", "workflow-does-not-attribute-merge-to-run")
		return nil
	}
	legacy, observedInRun, err := e.store.FlowMergeObservation(ctx, tx, issue.Project, *own, run.BeganAt)
	if err != nil {
		return err
	}
	if legacy {
		judge("not-delivered", "merge-before-record")
		return nil
	}
	if own.MergedAt.IsZero() && !observedInRun {
		judge("not-delivered", "undated-merge-not-first-observed-in-run")
		return nil
	}
	delivered, err := e.store.DeliverFlowRun(ctx, tx, run.ID, issue, *own, e.now())
	if err != nil {
		return err
	}
	if delivered {
		judge("delivered", "workflow-recorded-own-merge")
	} else {
		judge("not-delivered", "pull-request-already-delivered")
	}
	return nil
}
