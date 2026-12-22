package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// ReopenNoReaderNoticeTx clears, through tx, how the architect's notice row row of a pod no path
// can read ended, on the observation that queued it (workspace_no_reader_observations): the
// outcome and the moment of delivery go back to none, as for a row that waits. The daemon calls it
// in the transaction that queues a copy of that notice (its reholdNotice): a listener that answered
// the publish, which wrote NoReaderDelivered (EndNoReaderNoticeTx), can report after it that the
// forward did not reach the architect's session, and the record must not say delivered while the
// copy waits. The copy writes the record of row when it ends. Only the architect's notice is queued
// again, so the controller's record is never cleared. It takes the lifecycle serializer, as every
// writer of the observations does. It answers whether an observation names row: one the way back's
// delete of the table left no record of answers false.
func ReopenNoReaderNoticeTx(ctx context.Context, tx pgx.Tx, row int64) (bool, error) {
	if row <= 0 {
		return false, fmt.Errorf("the reopen of the architect's notice row %d of a pod no path can read needs the row", row)
	}
	if err := treelifecycle.Serialize(ctx, tx); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update workspace_no_reader_observations set architect_outcome = null, architect_delivered_at = null
		where architect_outbox_id = $1`, row)
	if err != nil {
		return false, fmt.Errorf("clear how the architect's notice row %d of a pod no path can read ended: %w", row, err)
	}
	return tag.RowsAffected() == 1, nil
}

// A retry can still be queued after the controller's delivery receipt committed.
// Do not replace that receipt when settling the retired row.
func EndConvertedNoReaderNoticeTx(ctx context.Context, tx pgx.Tx, row int64) error {
	if err := treelifecycle.Serialize(ctx, tx); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update workspace_no_reader_observations
		set controller_outcome = 'not delivered: recorded as an operator fault'
		where controller_outbox_id = $1 and controller_outcome is null`, row)
	if err != nil {
		return fmt.Errorf("end the converted no-reader notice %d: %w", row, err)
	}
	return nil
}
