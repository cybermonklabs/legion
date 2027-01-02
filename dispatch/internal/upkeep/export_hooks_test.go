//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (c *Config) OnEnqueue(fn func(ctx context.Context, tx pgx.Tx, key string, action QueueAction) error) {
	c.enqueued = fn
}

func (w *TestWorker) AfterIssueMarks(fn func(context.Context) error) {
	w.afterIssueMarks = fn
}

func (w *TestWorker) BeforeBatchCommit(fn func(context.Context) error) {
	w.beforeBatchCommit = fn
}

func (w *TestWorker) BeforeActivationFill(fn func(context.Context, pgx.Tx) error) {
	w.beforeActivationFill = fn
}

func (w *TestWorker) BeforeHeldRetry(fn func()) {
	w.beforeHeldRetry = fn
}

func (w *TestWorker) BeforeWindowsDrop(fn func(context.Context) error) {
	w.beforeWindowsDrop = fn
}
