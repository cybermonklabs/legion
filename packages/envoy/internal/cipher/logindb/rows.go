package logindb

import (
	"context"
	"crypto/rand"
	"encoding/hex"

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
func DeleteInBatches(ctx context.Context, pool *pgxpool.Pool, statement string) error {
	for range 10 {
		tag, err := pool.Exec(ctx, statement, deleteBatch)
		if err != nil || tag.RowsAffected() < deleteBatch {
			return err
		}
	}
	return nil
}
