package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// forwardMergeRead closes its state-read transaction before minting credentials,
// fetching or computing trees. The returned fact fences a stale or repeated read.
func (r *outbox) forwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead) error {
	if r.forwardGit == nil {
		return errors.New("forward-merge executor has no resolved Git runner")
	}
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		prs, err := r.records.TaskPullRequestRows(ctx, tx, row.Issue)
		if at := slices.IndexFunc(prs, func(pr record.PullRequest) bool { return pr.Number == payload.Number }); at >= 0 {
			pr = &prs[at]
		}
		return err
	}); err != nil {
		return err
	}
	if issue == nil || !record.StandsIn(*issue, phase.Merging) || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != payload.Head ||
		pr.MergeForward == nil || pr.MergeForward.Head != payload.OldHead || pr.MergeForward.Read == nil || pr.MergeForward.Read.State != "" {
		return nil
	}
	repo, err := ghrepo.Parse("the forward-merge repository", pr.Repo)
	if err != nil {
		return err
	}
	mint := func() (string, error) {
		if r.tokens == nil {
			return "", errors.New("forward-merge read has no GitHub App token manager")
		}
		served := r.repositories.serving(repo)
		lease, err := r.tokens.ReadToken(ctx, appauth.Implement, served.Owner())
		if err != nil {
			return "", err
		}
		return lease.Token, nil
	}
	origin := workspace.OriginWithToken(workspace.GitHubURL(repo), mint, r.stateDir)
	if r.forwardOrigin != nil {
		origin = r.forwardOrigin(ctx, repo)
	}
	clean, failed := workspace.CleanForwardMerge(ctx, r.forwardGit, origin,
		r.stateDir, payload.OldHead, payload.Head, issue.DefaultBranch)
	if failed != nil {
		r.log.Warn("forward merge has no clean Git evidence; the reviewer must read it", "issue", row.Issue, "head", payload.Head, "error", failed)
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Number: payload.Number, OldHead: payload.OldHead, Head: payload.Head, Clean: failed == nil && clean}, r.handlers...)
	return err
}
