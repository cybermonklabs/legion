//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func WriteTaskNoticeBatch(ctx context.Context, database *store.Store, broker *events.Broker, issue *string, cause int64, notices []legionkit.TaskNoticeMessageForTest) ([]model.Event, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	appended, err := legionkit.AppendTaskNoticeMessagesForTest(ctx, tx, broker, nil, issue, legionkit.TaskWorkflowActor, cause, notices)
	if err != nil {
		return nil, err
	}
	return appended, tx.Commit(ctx)
}
