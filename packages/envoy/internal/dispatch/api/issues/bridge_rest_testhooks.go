//go:build testhooks

package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

const EventFeedRouteForTest = eventFeedRoute

var FindEndUnderIssueForTest = findEndUnderIssue

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout

func LockTaskPullRequestsForTest(ctx context.Context, tx pgx.Tx, pulls ...report.ResultPullRequest) error {
	reads := taskPullReads{observed: make(map[report.ResultPullRequest]*delivery.PullRequestHead, len(pulls))}
	for _, pull := range pulls {
		reads.observed[pull] = nil
	}
	return reads.lock(ctx, tx)
}

type ResolvedCheckForTest = ResolvedCheck
