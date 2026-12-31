package platform

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func DeleteSweepBatches(ctx context.Context, pool *store.Pool, sql string, args ...any) error {
	for !core.SweepStopped(ctx) {
		tag, err := pool.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < core.MaintenanceSweepBatch {
			break
		}
	}
	return nil
}
