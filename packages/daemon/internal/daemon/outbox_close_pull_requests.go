package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeTaskPullRequests closes each pull request the row names, of tasks of the row's issue (the
// other tasks' at the merge, a removed task's at the version that removed it), as branchClient makes
// each write of a branch (the implement App), within branchRowTimeout: the row's comment is written
// on each, once (closeComment), then it is closed (ghbranch.ClosePullRequest). A pull request GitHub
// shows closed already is done, with no comment, so a row that runs again, or one that a failure or
// a wait cut short and that runs again, closes only those still open. Its validator drops a row of
// a generation the issue has left.
func (r *outbox) closeTaskPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose, issue record.Issue) error {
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
