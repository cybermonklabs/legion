package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

// DeliverRunAtMerge records the open run's delivery at the one pull request of pulls that can be this
// run's. The caller passes the pull requests Dispatch's workflow snapshot shows merged into a protected
// branch for an issue with a delivered attempt. A pull request opened after the GitHub intake was
// retired has no pull_requests row, so the snapshot stands in for it, and the time is the daemon's
// clock. The snapshot carries no merge time and links no pull request to an attempt or a run, so each
// read records when the daemon first saw each merge, whether a run is open or not. A pull request is
// this run's only where mergeOfRun says so; where more than one is, the match is ambiguous and gets no
// credit. DeliverFlowRun takes one delivery per run and refuses a pull request an earlier run of the
// issue delivered.
func (e *Engine) DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	for _, pr := range pulls {
		pr.Issue = key
		if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, pr, e.now()); err != nil {
			return err
		}
	}
	run, err := e.store.OpenFlowRunOf(ctx, tx, *issue)
	if err != nil || run == nil || run.DeliveredAt != nil {
		return err
	}
	var ofRun []record.PullRequest
	for _, pr := range pulls {
		pr.Issue = key
		if of, err := e.mergeOfRun(ctx, tx, *issue, *run, pr); err != nil {
			return err
		} else if of {
			ofRun = append(ofRun, pr)
		}
	}
	if len(ofRun) != 1 {
		e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", run.ID, "pull_requests_of_run", len(ofRun),
			"verdict", "not-delivered", "reason", "dispatch-snapshot-no-single-merge-of-run")
		return nil
	}
	pr := ofRun[0]
	if delivered, err := e.store.DeliverFlowRun(ctx, tx, run.ID, *issue, pr, e.now(), e.renamePartner(pr.Repo)); err != nil || !delivered {
		return err
	}
	e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", run.ID,
		"pull_request", prName(pr.Repo, pr.Number), "verdict", "delivered", "reason", "dispatch-snapshot-protected-merge")
	return nil
}

// mergeOfRun reports whether pr, which Dispatch's snapshot of issue shows merged, can be the delivery of
// run. The daemon must have first seen the merge in the run: not before it began, nor before the flow
// record (legacy). And the daemon must hold pr as issue's: its link names no other issue and was not
// refused as a fork's or another issue's, and no GitHub-era row of it names another issue.
func (e *Engine) mergeOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.FlowRun, pr record.PullRequest) (bool, error) {
	legacy, observedInRun, err := e.store.FlowMergeObservation(ctx, tx, issue.Project, pr, run.BeganAt, e.renamePartner(pr.Repo))
	if err != nil || legacy || !observedInRun {
		return false, err
	}
	link, err := ghrepo.Under(e.cfg.RepositoryRenames, pr.Repo, func(name string) (*record.PullRequestLink, error) {
		return e.store.PullRequestLinkOf(ctx, tx, name, pr.Number)
	})
	if err != nil || link != nil && (link.Issue != issue.Key || link.Refused.OutOfSet()) {
		return false, err
	}
	row, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, pr.Repo, pr.Number)
	return err == nil && (row == nil || row.Issue == issue.Key), err
}

// renamePartner is the other name of repo where the configuration renames it, else "".
func (e *Engine) renamePartner(repo string) string {
	if partner, renamed := e.cfg.RepositoryRenames.Partner(repo); renamed {
		return partner.String()
	}
	return ""
}

// CloseDelivered records one automatic Close decision for each exact delivered revision.
func (e *Engine) CloseDelivered(ctx context.Context, tx pgx.Tx, key, status string, revision int64) error {
	if status == record.DoneStatus {
		return nil
	}
	if revision == 0 {
		if _, waiting, err := e.store.OutboxWaiting(ctx, tx, key, record.OutboxKindDispatchStatus); err != nil || waiting {
			return err
		}
	}
	issue := record.Issue{Key: key, Generation: 1}
	stored, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if stored != nil {
		issue = *stored
	}
	if revision == 0 {
		issue.DispatchStatus = status
		return e.status(ctx, tx, issue, phase.Done, "")
	}
	queued, err := record.AutomaticCloseQueued(ctx, tx, key, issue.Generation, revision)
	if err != nil || queued {
		return err
	}
	newDecision, err := e.store.MarkProcessed(ctx, tx, "automatic-close", fmt.Sprintf("%s/%d/%d", key, issue.Generation, revision))
	if err != nil || !newDecision {
		return err
	}
	request := record.CloseRequest(status, "", issue.Generation)
	request.CloseRevision = revision
	return e.enqueue(ctx, tx, key, request)
}
