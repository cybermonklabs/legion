package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (r *outbox) pullRequestBranchRead(ctx context.Context, row record.OutboxRow, payload record.PullRequestBranchRead) error {
	if r.openPullRequestsOn == nil || r.heardSpelling == nil || r.mergeStateWait == nil {
		return errors.New("branch read executor has no read of a branch's open pull requests from GitHub")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	closed := fmt.Sprintf("%s#%d", payload.Repo, payload.Number)
	if issue == nil || issue.Generation != payload.Generation || issue.GitHubRepo == "" {
		r.log.Info("outbox branch read finished: the issue moved on since the close of its last open pull request, so nothing is read",
			"row", row.ID, "issue", row.Issue, "closed", closed, "generation", payload.Generation)
		return nil
	}
	attempt := row.Attempts + 1
	repo := r.heardSpelling(issue.GitHubRepo)
	streamAt := r.streamAt
	if streamAt == nil {
		streamAt = streamPointWithoutConsumers
	}
	at, err := streamAt(ctx)
	if err != nil {
		return fmt.Errorf("read the stream's position before the read of %s's branches: %w", row.Issue, err)
	}
	var open []intake.PullRequestOpened
	var failed []string
	var lastErr error
	for _, branch := range payload.Branches {
		bounded, cancel := context.WithTimeout(ctx, issueRead)
		pulls, err := r.openPullRequestsOn(bounded, issue.GitHubRepo, branch)
		cancel()
		if err != nil {
			failed, lastErr = append(failed, fmt.Sprintf("%s: %v", branch, err)), err
			continue
		}
		for _, pull := range pulls {
			r.log.Info("outbox branch read: GitHub holds an open pull request on a branch of the issue's tasks",
				"row", row.ID, "issue", row.Issue, "closed", closed, "repo", repo, "pullRequest", pull.Number, "branch", branch, "head", pull.Head.SHA)
			open = append(open, intake.OpenedOn(repo, branch, pull))
		}
	}
	if len(failed) > 0 && attempt < mergeStateLadderReads {
		delay := r.readAgainAfter(lastErr)
		r.log.Warn("outbox branch read: a read of GitHub failed; it reads again",
			"row", row.ID, "issue", row.Issue, "closed", closed, "attempt", attempt, "attempts", mergeStateLadderReads, "wait", delay, "failed", failed)
		return wait.Until(r.now().UTC().Add(delay), fmt.Sprintf("the read of %s's branches reads GitHub again in %s, after attempt %d of %d failed: %s",
			row.Issue, delay, attempt, mergeStateLadderReads, strings.Join(failed, "; ")))
	}
	unread := strings.Join(failed, "; ")
	if unread != "" {
		r.log.Error("outbox branch read: the read of the last attempt failed; the close is decided on what the other branches showed",
			"row", row.ID, "issue", row.Issue, "closed", closed, "attempts", mergeStateLadderReads, "failed", failed)
	}
	slices.SortFunc(open, func(a, b intake.PullRequestOpened) int { return cmp.Compare(a.Number, b.Number) })
	fact := intake.PullRequestBranchReadDone{Issue: row.Issue, Generation: payload.Generation, Repo: payload.Repo, Number: payload.Number,
		Open: open, Unread: unread, StreamAt: at}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", record.PullRequestBranchReadEventID(row.Issue, row.ID), fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the read of %s's branches after the close of %s: %w", row.Issue, closed, err)
	}
	return nil
}

const (
	mergeStateLadderReads = 5
	mergeStateLadderWait  = 30 * time.Second
)

func (w *workflowRuntime) mergeStateWait() time.Duration {
	if w.mergeStateRetry > 0 {
		return w.mergeStateRetry
	}
	return mergeStateLadderWait
}

func (r *outbox) readAgainAfter(failed error) time.Duration {
	after, _ := githubrest.RetryAfter(failed)
	return max(r.mergeStateWait(), after)
}
