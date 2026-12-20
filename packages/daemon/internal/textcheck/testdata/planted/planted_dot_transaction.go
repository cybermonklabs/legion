package daemon

import (
	"context"

	. "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func plantedDotOwner(ctx context.Context, raw *pgxpool.Pool) error {
	return BeginFunc(ctx, raw, func(Tx) error { return nil }) // L15 reported: R1, through a dot import
}
