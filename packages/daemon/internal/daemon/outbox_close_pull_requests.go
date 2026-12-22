package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeTaskPullRequests closes each pull request the row names, of tasks of the row's issue (the
// other tasks' at the merge, a removed task's at the version that removed it), as branchClient makes
// each write of a branch (the implement App), within branchRowTimeout: the row's comment is written
// on each, once (closeComment), then it is closed (ghbranch.ClosePullRequest). A pull request GitHub
// shows closed already is done, with no comment, so a row that runs again, or one that a failure or
// a wait cut short and that runs again, closes only those still open. A row of a generation the
// issue has left finishes without acting.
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
	for _, number := range payload.Numbers {
		closed, err := r.closeTaskPullRequest(ctx, row, github, repo, &issue, number, payload.Comment)
		if err != nil {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		if !closed {
			continue
		}
		r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
			"comment", payload.Comment)
	}
	return nil
}

func (r *outbox) closeTaskPullRequest(ctx context.Context, row record.OutboxRow, github githubrest.Client, repo ghrepo.Repository, issue *record.Issue, number int, comment string) (bool, error) {
	open, err := ghbranch.PullRequestOpen(ctx, github, repo, number)
	if err != nil || !open {
		return false, err
	}
	recorded, err := issue.Repository()
	if err != nil {
		return false, err
	}
	if err := r.closeComment(ctx, row, issue.Key, github, repo, recorded, number, comment); err != nil {
		return false, err
	}
	if err := ghbranch.ClosePullRequest(ctx, github, repo, number); err != nil {
		return false, err
	}
	return true, nil
}
