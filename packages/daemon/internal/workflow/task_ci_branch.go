package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// RecoverTaskCIRef applies the GitHub read at the task, repository and generation
// that asked for it. A concurrent push or a plan change wins over its snapshot.
func (e *Engine) RecoverTaskCIRef(ctx context.Context, tx pgx.Tx, task record.TaskID, repo, branch string, prior record.TaskCIRefVersion, head string, at time.Time) error {
	issue, err := e.store.Issue(ctx, tx, task.Issue())
	if err != nil || issue == nil {
		return err
	}
	if issue.Generation != task.Generation() || !e.cfg.RepositoryRenames.Same(issue.GitHubRepo, repo) {
		return nil
	}
	changed, err := record.RecoverTaskCIRef(ctx, tx, task, branch, prior, head, at)
	if err != nil || !changed {
		return err
	}
	return e.taskCIHeadMoved(ctx, tx, issue.Key, repo, branch, head, at)
}

func (e *Engine) taskCIHeadMoved(ctx context.Context, tx pgx.Tx, issue, repo, branch, head string, at time.Time) error {
	key := fmt.Sprintf("testing:branch-head:%s:%s:%s:%s:%s", issue, repo, branch, head, at.UTC().Format(time.RFC3339Nano))
	return pastTheSinksHold(e.coreEvents.Testing(ctx, tx, issue, key, coreworkflow.CauseHeadMove, record.TestingWait{}))
}
