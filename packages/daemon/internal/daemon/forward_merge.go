package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// forwardMergeRead runs the read in Git of a head pushed to the pull request of an issue in
// merging (record.ForwardMergeRead), which the workflow queued with the read pending on the
// record (workflow's readForwardMerge). It first reads the issue and the pull request the row
// names, in one read-only transaction that it closes before anything else, by the workflow's rule
// for these rows (workflow.ForwardMergeReadAt), and finishes the row with no read, with one line,
// where the record's read is no longer the row's: the pull request moved past the row's head, an
// ask replaced the read, or it was answered.
//
// Otherwise Git reads whether the head is a clean forward merge of the head before it and the
// issue's default branch (workspace.CleanForwardMerge), in a fresh bare repository under the
// daemon's state directory, fetching from GitHub with the implement App's read lease of the owner
// GitHub holds the repository under now, minted only when the fetch runs, as a review clone's
// fetch mints its own (ensureReviewClone). A read that fails is not clean, and its line says why.
// It then applies what Git showed (intake.ForwardMergeComputed) under an event id that names the
// row, so a row run again after its finish was lost applies it once; the workflow writes it only
// while the record's read is still the row's (workflow's forwardMergeComputed).
func (r *outbox) forwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead) error {
	if r.forwardGit == nil {
		return errors.New("forward-merge read executor has no Git runner")
	}
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, err = workflow.ForwardMergeReadAt(ctx, r.records, tx, row.Issue, payload)
		return err
	}); err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "oldHead", payload.OldHead, "head", payload.Head}
	if issue == nil || pr == nil {
		r.log.Info("outbox forward-merge read finished without a read: the record's read is no longer of this head", attributes...)
		return nil
	}
	repo, err := ghrepo.Parse("the repository of "+row.Issue+"'s pull request", pr.Repo)
	if err != nil {
		return err
	}
	mint := func() (string, error) {
		if r.tokens == nil {
			return "", errors.New("forward-merge read executor has no GitHub App token manager")
		}
		served := r.repositories.serving(repo)
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", fmt.Errorf("mint the implement App's read token for %s to read the head %s pushed: %w", served, row.Issue, err)
		}
		return lease.Token, nil
	}
	origin := workspace.OriginWithToken(workspace.GitHubURL(repo), mint, r.stateDir)
	if r.forwardOrigin != nil {
		origin = r.forwardOrigin(ctx, repo)
	}
	clean, failed := workspace.CleanForwardMerge(ctx, r.forwardGit, origin, r.stateDir, payload.OldHead, payload.Head, issue.DefaultBranch)
	if failed != nil {
		r.log.Warn("outbox forward-merge read: Git could not read the head, so it is not clean", append(attributes, "error", failed)...)
	} else {
		r.log.Info("outbox forward-merge read: Git read the head", append(attributes, "clean", clean)...)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge-read:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Number: payload.Number, OldHead: payload.OldHead, Head: payload.Head, Clean: failed == nil && clean},
		r.handlers...); err != nil {
		return fmt.Errorf("apply the read in Git of %s's pull request #%d at %s: %w", row.Issue, payload.Number, payload.Head, err)
	}
	return nil
}
