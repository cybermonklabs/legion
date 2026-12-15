package workflowcore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Events is the workflow core's runner as the engine's own handlers reach it (the engine's
// CoreEvents): each event a handler observes is applied to its issue's state in the handler's
// transaction, after the handler's own writes, inside the handler's fact, which settles it.
type Events struct {
	runner CompletionRunner
	core   Core
	pool   store.TxPool
}

// NewEvents is the door of the engine's handlers to runner, the runner of c (Runner), which reads
// the issue and converts each pull request through c on pool.
func NewEvents(pool store.TxPool, runner CompletionRunner, c Core) Events {
	return Events{runner: runner, core: c, pool: pool}
}

// PullRequest applies the core's pull_request event under key to issue: pr, as the handler wrote
// it, opened, reopened or moved while task stands in implementing; own says pr is the task's own
// pull request, and tells that a head other than the commit of the implementer's held completion is
// told to the architect.
func (e Events) PullRequest(ctx context.Context, issue, key, task string, pr record.PullRequest, own, tells bool) error {
	var read workflow.PullRequest
	if err := store.Transact(ctx, e.pool, func(ctx context.Context, tx pgx.Tx) error {
		stood, err := e.core.issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		read = e.core.pullRequestOf(stood, pr)
		return nil
	}); err != nil {
		return err
	}
	if _, err := e.runner.Apply(ctx, issue, key, Event(issue, workflow.NewPullRequest(0, workflow.PullRequestEvent{Task: task, PullRequest: read, Own: own,
		Tells: tells}))); err != nil {
		return fmt.Errorf("apply the pull request event of %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	return nil
}
