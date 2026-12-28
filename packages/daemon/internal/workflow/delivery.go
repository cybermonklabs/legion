package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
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
	selected, err := e.store.MergeRunPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var pr *record.PullRequest
	for i := range selected {
		if selected[i].Number == snapshot.Number && e.sameRepository(selected[i].Repo, snapshot.Repo) {
			pr = &selected[i]
			break
		}
	}
	linked := len(selected) == 0 && takenLinked != nil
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

// DeliverRunAtMerge records the open run's delivery at the first of pulls that no earlier run
// delivered. The caller passes the pull requests Dispatch's workflow snapshot shows merged into a
// protected branch for an issue with a delivered attempt. A pull request opened after the GitHub
// intake was retired has no pull_requests row, so the snapshot stands in for it, and the time is the
// daemon's clock: the snapshot carries no merge time. DeliverFlowRun takes one delivery per run and
// refuses a pull request an earlier run of the issue delivered, so a replay records nothing more.
func (e *Engine) DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	run, err := e.store.OpenFlowRunOf(ctx, tx, *issue)
	if err != nil || run == nil || run.DeliveredAt != nil {
		return err
	}
	for _, pr := range pulls {
		pr.Issue = key
		otherRepo := ""
		if partner, renamed := e.cfg.RepositoryRenames.Partner(pr.Repo); renamed {
			otherRepo = partner.String()
		}
		delivered, err := e.store.DeliverFlowRun(ctx, tx, run.ID, *issue, pr, e.now(), otherRepo)
		if err != nil {
			return err
		}
		if delivered {
			e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", run.ID,
				"pull_request", prName(pr.Repo, pr.Number), "verdict", "delivered", "reason", "dispatch-snapshot-protected-merge")
			return nil
		}
	}
	return nil
}

// CloseDelivered queues the close of an issue that Dispatch shows delivered with its checks passed, unless a status write of it still waits.
func (e *Engine) CloseDelivered(ctx context.Context, tx pgx.Tx, key, status string) error {
	if _, waiting, err := e.store.OutboxWaiting(ctx, tx, key, record.OutboxKindDispatchStatus); err != nil || waiting {
		return err
	}
	issue := record.Issue{Key: key, Generation: 1}
	stored, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if stored != nil {
		issue = *stored
	}
	issue.Status = status
	return e.status(ctx, tx, issue, record.DoneStatus, "")
}
