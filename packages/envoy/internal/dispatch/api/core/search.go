package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

const SearchDefaultPlans = `set local plan_cache_mode to default`
const SearchCustomPlans = `set local plan_cache_mode = force_custom_plan`

func (s *Server) SendInOneTrip(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	if _, atCut := asof.CutFrom(ctx); atCut {
		for _, queued := range batch.QueuedQueries {
			for at, argument := range queued.Arguments {
				if encoded, bytes := argument.([]byte); bytes {
					queued.Arguments[at] = string(encoded)
				}
			}
		}
	}
	return s.Deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, batch)
}
