package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RankOrders is what a write leaves to the publisher of the delivery orders: the issues that it moves,
// and the projects whose order it found to move.
type RankOrders struct {
	seeds []deliveryrank.Seed
	moved []string
}

// ReadRankOrders reads the projects whose delivery order a write of these seeds can move. The order of
// another project cannot move, and a new revision of it would tell its readers that an issue hidden
// from them changed. It locks no project, so it misses one that a link adds which commits while the
// write goes on: the publisher finds that one (QueueRankOrders).
//
// It reads issues and links that the caller may not see, so each route that reaches it declares
// store.OwnerFindsMovedRankOrders.
func ReadRankOrders(ctx context.Context, tx pgx.Tx, seeds []deliveryrank.Seed) (RankOrders, error) {
	moved, err := deliveryrank.MovedProjects(ctx, tx, seeds)
	return RankOrders{seeds: seeds, moved: moved}, err
}

// QueueRankOrders stages the projects that orders found, and leaves the write's seeds to the
// publisher. The commit raises the revision of each staged project, and the publisher reads and
// publishes the orders after it. It also reads the projects of the seeds again then, and stages those
// that the write missed, so the order of each of them is published though no server of the write is
// left.
func (s *Server) QueueRankOrders(ledger *docs.Ledger, orders RankOrders) error {
	if len(orders.seeds) == 0 {
		return nil
	}
	return ledger.Queue(func(batch *store.WriteBatch) error {
		if len(orders.moved) > 0 {
			batch.Queue("stage the delivery orders that the write can move", `
				insert into delivery_rank_order_wakes (project_key) select unnest($1::text[])
				on conflict do nothing`, orders.moved)
		}
		batch.Queue("leave the write's issues to the publisher of the delivery orders", `
			with written as (insert into delivery_rank_order_writes (seeds, staged) values ($1, $2) returning id)
			select pg_notify('dispatch_rank_orders', '') from written`, orders.seeds, orders.moved)
		return nil
	})
}
