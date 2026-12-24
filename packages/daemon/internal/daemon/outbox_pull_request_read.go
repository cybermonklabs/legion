package daemon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (r *outbox) hasPullRequestRead() bool {
	return r.readPullRequest != nil && r.followHead != nil && r.readMergeabilityAnswer != nil && r.applyMergeabilityAnswer != nil &&
		r.mergeStateWait != nil && r.queueMergeStateFollow != nil
}

func (r *outbox) issuePullRequestRow(ctx context.Context, key string, repoOf func(issueRepo string) string, number int,
	alsoRead func(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error,
) (*record.Issue, *record.PullRequest, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, key); err != nil || issue == nil {
			return err
		}
		if pr, err = r.records.PullRequestRowByNumber(ctx, tx, repoOf(issue.GitHubRepo), number); err != nil {
			return err
		}
		if pr != nil && pr.Issue != key {
			pr = nil
		}
		if pr == nil || alsoRead == nil {
			return nil
		}
		return alsoRead(ctx, tx, *pr)
	})
	return issue, pr, err
}

func (r *outbox) boundedPullRequestRead(ctx context.Context, pr record.PullRequest) (github githubrest.Client, pull githubPullRequest, readAt time.Time, failed error) {
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	sentAt := r.now().UTC()
	github, pull, failed = r.readPullRequest(bounded, pr)
	cancel()
	pull.sentAt = sentAt
	return github, pull, r.now().UTC(), failed
}

func (r *outbox) applyMergedAnswer(ctx context.Context, pr record.PullRequest, pull githubPullRequest, eventID, line string, attributes []any) error {
	r.log.Info(line, append(attributes, "readHead", pull.Head.SHA, "base", pull.Base.Ref, "mergeCommit", pull.MergeCommitSHA, "mergedAt", pull.MergedAt)...)
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", eventID, intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
		HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...)
	return err
}
