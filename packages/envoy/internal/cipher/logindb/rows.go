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

// Rows are the rows of a table that an SQL condition picks. Table is the table's name, ready for a statement,
// and Key the column of its primary key. Condition can call a row p. The rows with the lowest value in the
// column Order go first.
type Rows struct{ Table, Key, Condition, Order string }

func (r Rows) statement() string {
	return `with over as materialized (select p.` + r.Key + ` from ` + r.Table + ` p
		where ` + r.Condition + ` order by p.` + r.Order + ` limit $1 for update skip locked)
		delete from ` + r.Table + ` p using over where p.` + r.Key + ` = over.` + r.Key
}

// DeleteInBatches deletes rows, 1,000 at a time, until none is left, and at most 10,000. It leaves a row that
// another transaction has locked to a later call.
//
// The rows of a batch are picked in a "with ... as materialized", which runs once. PostgreSQL may run a
// limited subquery once for each row of the table, which takes seconds, and one that skips locked rows picks
// others each time, so that more than the batch go.
//
// No connection keeps the plan: one that was made while the table held a single row takes seconds for each
// round once the table is full.
func DeleteInBatches(ctx context.Context, pool *pgxpool.Pool, rows Rows) error {
	for range 10 {
		tag, err := pool.Exec(ctx, rows.statement(), pgx.QueryExecModeExec, deleteBatch)
		if err != nil || tag.RowsAffected() < deleteBatch {
			return err
		}
	}
	return nil
}
