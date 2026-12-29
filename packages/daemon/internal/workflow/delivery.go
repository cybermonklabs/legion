package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) deliveryOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, snapshot record.Merge, takenLinked *record.PullRequest) error {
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
	pr := own
	linked := own == nil && takenLinked != nil
	if linked {
		pr = takenLinked
	}
	if !record.IssueMerged(pr) || pr.Number != snapshot.Number || !e.sameRepository(pr.Repo, snapshot.Repo) {
		judge("not-delivered", "not-the-merging-tasks-own-merge")
		return nil
	}
	retro, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var ofRun bool
	if linked {
		ofRun = madeInRun(pr, false, issue, retro)
	} else {
		ofRun = ownMergeOfRun(pr, issue, retro)
	}
	if !ofRun {
		judge("not-delivered", "workflow-does-not-attribute-merge-to-run")
		return nil
	}
	otherRepo := ""
	if partner, renamed := e.cfg.RepositoryRenames.Partner(pr.Repo); renamed {
		otherRepo = partner.String()
	}
	legacy, observedInRun, err := e.store.FlowMergeObservation(ctx, tx, issue.Project, *pr, run.BeganAt, otherRepo)
	if err != nil {
		return err
	}
	if legacy {
		judge("not-delivered", "merge-before-record")
		return nil
	}
	if pr.MergedAt.IsZero() && !observedInRun {
		judge("not-delivered", "undated-merge-not-first-observed-in-run")
		return nil
	}
	delivered, err := e.store.DeliverFlowRun(ctx, tx, run.ID, issue, *pr, e.now(), otherRepo)
	if err != nil {
		return err
	}
	if delivered {
		if linked {
			judge("delivered", "workflow-took-linked-merge")
		} else {
			judge("delivered", "workflow-recorded-own-merge")
		}
	} else {
		judge("not-delivered", "pull-request-already-delivered")
	}
	return nil
}
