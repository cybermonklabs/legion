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
// on each, then it is closed (ghbranch.ClosePullRequest). A pull request GitHub shows closed already
// is done, so a row that runs again, or one that a failure cut short and that runs again on its
// backoff, closes only those still open. A row of a generation the issue has left finishes without
// acting.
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
		closed, err := ghbranch.ClosePullRequest(ctx, github, repo, number, payload.Comment, r.privateNameRules)
		if err != nil {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		if closed {
			r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
				"comment", payload.Comment)
		}
	}
	return nil
}

// setTaskPullRequestBase moves the pull request the row names, the own pull request of a task of
// the row's issue, onto the base its task reads now, once the merge of a task it needs that merges
// by itself landed (workflow's endTaskAtMerge), as branchClient makes each write of a branch (the
// implement App), within branchRowTimeout (ghbranch.SetPullRequestBase). A pull request GitHub
// shows closed, or on that base already, is done, so a row that runs again moves nothing. A row of
// a generation the issue has left finishes without acting.
func (r *outbox) setTaskPullRequestBase(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestBase) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox move of a task's pull request onto its base serves an earlier generation; finished without acting", "row", row.ID,
			"issue", issue.Key, "generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	moved, err := ghbranch.SetPullRequestBase(ctx, github, repo, payload.Number, payload.Base)
	if err != nil {
		return fmt.Errorf("move the pull request #%d of task %s of %s onto %s: %w", payload.Number, payload.Task, issue.Key, payload.Base, err)
	}
	if moved {
		r.log.Info("outbox moved the pull request of a task onto its base", "row", row.ID, "issue", issue.Key, "task", payload.Task,
			"pullRequest", payload.Number, "base", payload.Base)
	}
	return nil
}
