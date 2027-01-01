package platform

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func DeleteSweepBatches(ctx context.Context, pool *store.Pool, sql string, args ...any) error {
	for {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		tag, err := pool.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() < core.MaintenanceSweepBatch {
			return nil
		}
	}
}
