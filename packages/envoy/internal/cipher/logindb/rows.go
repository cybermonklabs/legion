package logindb

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewID is a new random id for a stored row: 32 bytes, in hex.
func NewID() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

const deleteBatch = 1000

// DeleteInBatches runs statement, which deletes at most $1 rows, until none is left for it, and at most
// 10,000 rows.
//
// The statement has to pick those rows in a "with ... as materialized", which runs once. PostgreSQL may run a
// limited subquery once for each row of the table, which takes seconds, and one that skips locked rows picks
// others each time, so that more than $1 go.
//
// No connection keeps the plan: one that was made while the table held a single row takes seconds for each
// round once the table is full.
func DeleteInBatches(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	for range 10 {
		tag, err := pool.Exec(ctx, statement, append([]any{pgx.QueryExecModeExec, deleteBatch}, args...)...)
		if err != nil || tag.RowsAffected() < deleteBatch {
			return err
		}
	}
	return nil
}
