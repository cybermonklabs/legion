//go:build testhooks

package testserver

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func WriteTaskNoticeBatch(ctx context.Context, database *store.Store, broker *events.Broker, issue *string, cause int64, notices []legionkit.TaskNoticeMessageForTest) ([]model.Event, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	appended, err := legionkit.AppendTaskNoticeMessagesForTest(ctx, tx, broker, issue, legionkit.TaskWorkflowActor, cause, notices)
	if err != nil {
		return nil, err
	}
	return appended, tx.Commit(ctx)
}
