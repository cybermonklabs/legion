// Package storetest is test support, which the rule does not read.
package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// HoldALock takes a lock in a test's own database.
func HoldALock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(1)") // allowed: test support is outside the rule
	return err
}
