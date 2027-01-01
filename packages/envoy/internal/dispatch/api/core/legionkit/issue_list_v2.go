package legionkit

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var ReadOneSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

func (s *Server) InReadSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Deps.Store.Pool, ReadOneSnapshot, read)
}
