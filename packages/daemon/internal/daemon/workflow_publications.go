package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) enqueueProjectController(ctx context.Context, tx pgx.Tx) error {
	return w.records.EnqueueProjectController(ctx, tx, w.dispatchProject, time.Now().UTC())
}

const roleHoldersPublishWindow = 7 * 24 * time.Hour

func (w *workflowRuntime) queueRoleHoldersPublish(ctx context.Context) error {
	now := time.Now().UTC()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := w.records.RecentClaimIssues(ctx, tx, w.dispatchProject, now.Add(-roleHoldersPublishWindow), now)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if err := w.enqueueRoleHolders(ctx, tx, issue, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue the role-holder publications of %s: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) roleHoldersChanged(ctx context.Context, c supervise.Claim) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.enqueueRoleHolders(ctx, tx, c.Issue, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the role-holder publication of %s: %w", c.Issue, err)
	}
	return nil
}

func (w *workflowRuntime) enqueueRoleHolders(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return nil
	}
	if _, err := store.EnqueueRoleHolders(ctx, tx, w.dispatchProject, issue, nextAt); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { w.wakeRoleHolders(issue) })
	return nil
}

func (w *workflowRuntime) wakeRoleHolders(issue string) {
	w.wakeOutbox(issue, record.OutboxKindRoleHoldersPublish)
}

func (w *workflowRuntime) wakeClaimRelease(issue string) {
	w.wakeOutbox(issue, record.OutboxKindClaimRelease)
}
