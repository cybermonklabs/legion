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

// The mechanics the outbox rows that each read one pull request from GitHub share (conflictConfirm,
// testingHeadRead). Each row keeps its own stop conditions, error policy, waits and last attempt.

// hasPullRequestRead says whether the outbox holds every runtime read a read row of a pull request
// runs on. attach gives them; an outbox a test builds by hand holds none, and such a row fails
// rather than reading nothing.
func (r *outbox) hasPullRequestRead() bool {
	return r.readPullRequest != nil && r.followHead != nil && r.readMergeabilityAnswer != nil && r.applyMergeabilityAnswer != nil &&
		r.mergeStateWait != nil && r.queueMergeStateFollow != nil
}

// issuePullRequestRow reads, in one read-only transaction, the issue key and the row of pull
// request number in the repository repoOf names for the issue's own repository, whichever task's
// row it is (record.Store.PullRequestRowByNumber). A row of another issue reads as none, so a row
// never acts on a pull request its issue does not hold. The issue is nil when the record does not
// hold it. alsoRead, when not nil, reads more of the row it found in the same transaction, so the
// caller judges the row and what alsoRead reads on one snapshot.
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

// boundedPullRequestRead reads pr from GitHub once, bounded by issueRead as the per-issue read
// bounds its own: the row's context has no deadline, so a read GitHub never answers would hold the
// row's lane. readAt is when the read ended, and the answer's sentAt when it was sent, both on the
// outbox's clock.
func (r *outbox) boundedPullRequestRead(ctx context.Context, pr record.PullRequest) (github githubrest.Client, pull githubPullRequest, readAt time.Time, failed error) {
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	sentAt := r.now().UTC()
	github, pull, failed = r.readPullRequest(bounded, pr)
	cancel()
	pull.sentAt = sentAt
	return github, pull, r.now().UTC(), failed
}

// applyMergedAnswer logs line, with attributes and the merge, and applies the merge GitHub answered
// for pr (pull.Merged) under eventID, as the webhook's merge would, at the head and base GitHub
// names.
func (r *outbox) applyMergedAnswer(ctx context.Context, pr record.PullRequest, pull githubPullRequest, eventID, line string, attributes []any) error {
	r.log.Info(line, append(attributes, "readHead", pull.Head.SHA, "base", pull.Base.Ref, "mergeCommit", pull.MergeCommitSHA, "mergedAt", pull.MergedAt)...)
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", eventID, intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: pull.MergeCommitSHA,
		HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...)
	return err
}
