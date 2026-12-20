package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queueTaskPullRequestOpen asks the outbox to open the pull request of the task whose branch is
// branch of repo (record.TaskBranch.OpenPullRequest), where an event says a commit landed on that
// branch: GitHub's push of it (push), or the merge of a pull request into it (merged). No step of a
// task none of whose steps implements opens its pull request, and the outbox opens it only at the
// end of the task's join (the daemon's openTaskPullRequest), so without this ask a commit a step
// pushes, a repaired join or a merged child's work, landing after a join that found nothing ahead
// of the task's base, reaches the task's merge in no pull request. It asks for a task of the
// issue's plan at its generation that has started and not ended, none of whose steps implements,
// with no pull request of its own in any state; the row compares the branch with the task's base
// when it runs, and opens none where nothing is ahead.
func (e *Engine) queueTaskPullRequestOpen(ctx context.Context, tx pgx.Tx, repo, branch string) error {
	key, ok := claim.BranchIssue(branch)
	if !ok {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !e.sameRepository(issue.GitHubRepo, repo) {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	id, ok := stored.TaskOfBranch(*issue, issue.GitHubRepo, branch)
	if !ok || stored.Implements(id) {
		return nil
	}
	task, _ := stored.TaskOf(id)
	switch task.State {
	case record.TaskRunning, record.TaskHeld, record.TaskPassed:
	default:
		return nil
	}
	own, err := e.store.PullRequestRowOfTask(ctx, tx, task.ID)
	if err != nil || own != nil {
		return err
	}
	return e.enqueue(ctx, tx, key, record.TaskBranch{Generation: issue.Generation, Task: id, OpenPullRequest: true})
}
