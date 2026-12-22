package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const heldPullRequestReadRetryCap = time.Hour

// Restore rows for reports that were already held when this daemon started. The
// handoff and the restore take the same fact lock so they cannot queue beside each other.
func (w *workflowRuntime) restoreHeldPullRequestReads(ctx context.Context, reads []startRead) error {
	for _, read := range reads {
		if !read.held {
			continue
		}
		if _, err := w.enqueueHeldStartRead(ctx, read.issue, read.task); err != nil {
			return fmt.Errorf("restore the held pull request read for %s/%s: %w", read.issue, read.task, err)
		}
	}
	return nil
}

func (w *workflowRuntime) enqueueHeldStartRead(ctx context.Context, key, task string) (bool, error) {
	var queued bool
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		payload, held, err := w.engine.HeldPullRequestReadAt(ctx, tx, *issue, task)
		if err != nil || !held {
			return err
		}
		if err := w.engine.EnqueueHeldPullRequestRead(ctx, tx, issue.Key, payload); err != nil {
			return err
		}
		queued = true
		return nil
	})
	return queued, err
}

func (r *outbox) heldPullRequestRead(ctx context.Context, row record.OutboxRow, value record.HeldPullRequestRead) error {
	if r.readHeldPullRequest == nil {
		return errors.New("held pull request read executor has no read of a pull request from GitHub")
	}
	return r.readHeldPullRequest(ctx, row.Issue, value)
}

func (w *workflowRuntime) readHeldPullRequest(ctx context.Context, key string, queued record.HeldPullRequestRead) error {
	var stillHeld bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || issue.Generation != queued.Generation {
			return err
		}
		current, held, err := w.engine.HeldPullRequestReadAt(ctx, tx, *issue, queued.Task)
		stillHeld = held && current == queued
		return err
	}); err != nil || !stillHeld {
		return err
	}
	return w.readHandoffPullRequest(ctx, taskRead{issue: key, task: queued.Task})
}
