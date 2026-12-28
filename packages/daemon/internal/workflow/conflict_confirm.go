package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func (e *Engine) pullRequestOnEntry(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	if afterStarts(ctx, s.issue.Key, func(ctx context.Context, tx pgx.Tx) error { return e.pullRequestOnEntry(ctx, tx, s) }) {
		return nil
	}
	pr, err := e.scopePullRequest(ctx, tx, s)
	if err != nil || pr == nil {
		return err
	}
	if s.walk.atImplementation(s.at()) {
		if err := e.dropForwardRead(ctx, tx, pr); err != nil {
			return err
		}
	}
	return e.tellConfirmedConflict(ctx, tx, s, pr)
}

func (e *Engine) conflictConfirmDone(ctx context.Context, tx pgx.Tx, fact intake.ConflictConfirmDone) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.Issue != fact.Issue {
		return intake.Result{}, err
	}
	if pr.ConflictRead == nil || pr.ConflictRead.Head != fact.Head || !pr.ConflictRead.At.Equal(fact.FirstReadAt) {
		return intake.Result{}, nil
	}
	first := *pr.ConflictRead
	pr.ConflictRead = nil
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.MarkPullRequestMergeStateUnread(ctx, tx, pr.Repo, pr.Number); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a second read did not confirm the conflict",
		"issue", pr.Issue, "pullRequest", pr.Number, "head", first.Head, "base", first.Base,
		"firstReadAt", first.At, "readAt", e.now(), "unread", fact.Unread)
	return intake.Result{}, nil
}
