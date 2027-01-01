//go:build testhooks

package issuestest

import (
	"context"

	"github.com/jackc/pgx/v5"

	apiMoveIssues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func ReadIssuesByKey(ctx context.Context, tx pgx.Tx, keys []string, moved bool) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	if len(keys) == 0 {
		return issues, nil
	}
	batch := &pgx.Batch{}
	apiMoveIssues.QueueIssuesByKeyForTest(ctx, batch, keys, moved, &issues)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return issues, nil
}
