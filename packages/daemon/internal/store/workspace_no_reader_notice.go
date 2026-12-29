package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func ReopenNoReaderNoticeTx(ctx context.Context, tx pgx.Tx, row int64) (bool, error) {
	if row <= 0 {
		return false, fmt.Errorf("the reopen of the architect's notice row %d of a pod no path can read needs the row", row)
	}
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update workspace_no_reader_observations set architect_outcome = null, architect_delivered_at = null
		where architect_outbox_id = $1`, row)
	if err != nil {
		return false, fmt.Errorf("clear how the architect's notice row %d of a pod no path can read ended: %w", row, err)
	}
	return tag.RowsAffected() == 1, nil
}
