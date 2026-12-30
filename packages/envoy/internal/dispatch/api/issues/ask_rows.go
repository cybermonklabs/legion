package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func attachAskBacklinkCounts(ctx context.Context, q core.Queryer, who model.Actor, asks []*model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	counts := map[string]int{}
	batch := &pgx.Batch{}
	if err := refs.QueueAskBacklinkCounts(ctx, batch, who, core.DistinctAskIDs(asks), counts); err != nil {
		return err
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	core.ApplyAskBacklinkCounts(asks, counts)
	return nil
}
