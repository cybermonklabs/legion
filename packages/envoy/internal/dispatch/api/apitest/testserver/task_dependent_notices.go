//go:build testhooks

package testserver

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func WriteTaskNoticeBatch(ctx context.Context, database *store.Store, broker *events.Broker, issue *string, cause int64, notices []legionkit.TaskNoticeMessageForTest) ([]model.Event, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	appended, err := legionkit.AppendTaskNoticeMessagesForTest(ctx, tx, broker, issue, cause, notices)
	if err != nil {
		return nil, err
	}
	return appended, tx.Commit(ctx)
}
