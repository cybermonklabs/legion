package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *outbox) closeTaskPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox close of task pull requests serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	recorded, err := issue.Repository()
	if err != nil {
		return err
	}
	for _, number := range payload.Numbers {
		failed := func(err error) error {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		open, err := ghbranch.PullRequestOpen(ctx, github, repo, number)
		if err != nil {
			return failed(err)
		}
		if !open {
			continue
		}
		if err := r.closeComment(ctx, row, issue.Key, github, repo, recorded, number, payload.Comment); err != nil {
			return failed(err)
		}
		if err := ghbranch.ClosePullRequest(ctx, github, repo, number); err != nil {
			return failed(err)
		}
		r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
			"comment", payload.Comment)
	}
	return nil
}
