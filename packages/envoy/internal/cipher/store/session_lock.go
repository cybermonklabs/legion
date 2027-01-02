package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func LockSession(ctx context.Context, tx pgx.Tx, name, carry string) error {
	key, err := json.Marshal([]string{"session", name, carry})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, string(key)); err != nil {
		return fmt.Errorf("lock the session: %w", err)
	}
	return nil
}
