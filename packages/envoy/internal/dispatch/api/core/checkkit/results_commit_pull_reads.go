package checkkit

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
}

func (c *ComparisonReader) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if c.answeredElsewhereHolds(repo, sha) {
		return commitDiscovery{}
	}
	c.storedHeads = nil
	now := Of(c.server).ResultsNow()
	if !c.ReadOnly && c.server.CommitPulls.Claim(repo, sha, now) {
		c.server.Hooks.AfterResultsClaim(ctx, repo, sha)
		return c.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	switch c.server.CommitPulls.Held(repo, sha, now) {
	case delivery.CommitPullCompleted:
		if !c.server.CommitPulls.CompletedSince(repo, sha, now, c.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		return commitDiscovery{failed: true}
	}
	return c.answerAlone(ctx, repo, sha, issue, now, read)
}

func (c *ComparisonReader) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		return c.readCommitPulls(ctx, repo, sha, now)
	}
	return read.pulls, read.err
}

func (c *ComparisonReader) readCommitPulls(ctx context.Context, repo, sha string, now time.Time) (delivery.CommitPulls, error) {
	read := c.server.Deps.Attributor.ReadCommitPullsForWrite
	if c.ReadOnly {
		read = c.server.Deps.Attributor.ReadCommitPulls
	}
	return read(ctx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), &c.Messages, repo, sha, now)
}

func (c *ComparisonReader) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	claims := &c.server.CommitPulls
	pulls, readErr := c.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if errors.Is(readErr, delivery.ErrCommitPullPaced) {
		// The budget refused the read: it sent nothing and stores nothing, and the claim goes back for
		// the next read. The commit's pull requests stay undiscovered, so the read answers as after a
		// failed discovery wherever a head it missed could change a check's answer.
		claims.Release(repo, sha, claimed)
		return commitDiscovery{failed: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, c.server.Deps.Store.Pool, c.server.Deps.Events, pulls, c.storedPulls)
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	c.server.Hooks.AfterResultsStore(ctx, repo, sha, storeErr)
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(storeErr)...)...)
		c.Answers.Add(pulls)
		if failed {
			claims.Fail(repo, sha, claimed)
			return commitDiscovery{learned: true, failed: true}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha)}
	case failed:
		claims.Fail(repo, sha, claimed)
		return commitDiscovery{learned: written > 0, failed: true}
	case !pulls.AtHead && c.holdsUntilHeadMoves(ctx, repo, pulls):
		until := delivery.CommitPullHeldUntil(sha, claimed)
		if allMergedForIssues(pulls) {
			until = delivery.CommitPullMergedHeldUntil(sha, claimed)
		}
		if _, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	case written > 0 && !pulls.AtHead:
		if until, accepted := claims.Settle(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	default:
		if until, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	}
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha)}
}

func (c *ComparisonReader) holdsUntilHeadMoves(ctx context.Context, repo string, pulls delivery.CommitPulls) bool {
	if pulls.OtherBase || c.nameMoved(repo) {
		return false
	}
	if c.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, c.server.Deps.Store.Pool)
		if err != nil {
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", apirefusal.LogFields(err)...)
			if ctx.Err() != nil {
				return false
			}
		}
		c.eventsArrive = &arrive
	}
	return *c.eventsArrive
}

const RecordAnsweredBound = 5 * time.Second

func (c *ComparisonReader) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.Clock().WithTimeout(context.WithoutCancel(ctx), RecordAnsweredBound)
		defer cancel()
	}
	c.recordedAnswer = true
	if err := delivery.RecordCommitPullAnswered(recordOn, c.server.Deps.Store.Pool, repo, sha, notBefore, Of(c.server).ResultsNow(), c.nameMoved(repo)); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
	}
}

func (c *ComparisonReader) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := c.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	if errors.Is(readErr, delivery.ErrCommitPullPaced) {
		return commitDiscovery{failed: true}
	}
	c.Answers.Add(pulls)
	learned := len(pulls.Heads) > 0
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
		return commitDiscovery{learned: learned, failed: true}
	}
	if unattributedPast(pulls, sha, issue) {
		return commitDiscovery{learned: learned, failed: true}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha)}
}

func allMergedForIssues(pulls delivery.CommitPulls) bool {
	return len(pulls.Heads) > 0 && !slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return head.State != "merged" || head.IssueKey == nil
	})
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
	})
}

func unattributedPast(pulls delivery.CommitPulls, sha, issueKey string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
			!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
	})
}

func logFailedDiscovery(repo, sha string, err error) {
	slog.Info("dispatch: GitHub did not answer the pull requests of a result's commit",
		append([]any{"repo", repo, "commit", sha}, apirefusal.LogFields(err)...)...)
}
