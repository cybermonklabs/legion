package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedOwnerRowLock(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := tx.Exec(ctx, "select key from issues where key = $1 for update", key)
	return err
}
