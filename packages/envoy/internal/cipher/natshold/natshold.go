package natshold

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const ReadDeadline = 500 * time.Millisecond

type Reading struct {
	Gen      uint64
	Phase    string
	HoldID   string
	SignedAt time.Time
	Sig      string
}

func Read(ctx context.Context, pool *pgxpool.Pool, schema string) (Reading, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadDeadline)
	defer cancel()
	row, found, err := Store{Pool: pool, Schema: schema}.Row(ctx)
	if err != nil || !found {
		return Reading{}, false, err
	}
	return Reading{Gen: row.Gen, Phase: row.Phase, HoldID: row.HoldID, SignedAt: row.SignedAt, Sig: row.Sig}, true, nil
}
