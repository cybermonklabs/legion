package natshold

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ReadDeadline bounds one Read: the connection's acquire and the whole transaction. The auth
// service reads the row inside a decision's 1.5 s budget, so a Postgres that does not answer costs
// a decision this much and no more.
const ReadDeadline = 500 * time.Millisecond

// Reading is the hold row as Read reads it: the columns its signature covers, and the signature.
type Reading struct {
	Gen      uint64
	Phase    string
	HoldID   string
	SignedAt time.Time
	Sig      string
}

// Read reads the hold row of schema's nats_hold through the Store's own read (Store.Row): a
// read-only transaction that first sets its search_path to pg_catalog and pg_temp, so no object
// another writer put in a schema of the pool's search path is resolved in its place, here under
// ReadDeadline. It answers found false for no row, and an error for any failure, a deadline passed
// included: the caller reads every error as unknown, whatever it read before. schema is public in
// a deployment; a test names the schema of its own.
func Read(ctx context.Context, pool *pgxpool.Pool, schema string) (Reading, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadDeadline)
	defer cancel()
	row, found, err := Store{Pool: pool, Schema: schema}.Row(ctx)
	if err != nil || !found {
		return Reading{}, false, err
	}
	return Reading{Gen: row.Gen, Phase: row.Phase, HoldID: row.HoldID, SignedAt: row.SignedAt, Sig: row.Sig}, true, nil
}
