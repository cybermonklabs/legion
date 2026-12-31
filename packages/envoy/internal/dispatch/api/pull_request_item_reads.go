package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) beginItemRead(ctx context.Context) (context.Context, pgx.Tx, model.Viewer, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return ctx, nil, model.Viewer{}, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ctx, nil, model.Viewer{}, err
	}
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err == nil && store.TransactionContext(tx) == nil {
		err = store.SetViewer(ctx, tx, store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})
	}
	if err != nil {
		tx.Rollback(ctx)
		return ctx, nil, model.Viewer{}, err
	}
	return ctx, tx, viewer, nil
}
