package core

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RefusedQueryer answers every read with Err.
type RefusedQueryer struct {
	Err error `json:"-" dispatch:"private"`
}

func (q RefusedQueryer) QueryRow(context.Context, string, ...any) pgx.Row {
	return RefusedRow(q)
}

func (q RefusedQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, q.Err
}

func (q RefusedQueryer) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return RefusedBatch(q)
}

type RefusedBatch struct {
	Err error `json:"-" dispatch:"private"`
}

func (r RefusedBatch) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.Err }

func (r RefusedBatch) Query() (pgx.Rows, error) { return nil, r.Err }

func (r RefusedBatch) QueryRow() pgx.Row { return RefusedRow(r) }

func (r RefusedBatch) Close() error { return r.Err }

func (RefusedBatch) Tx() pgx.Tx { return nil }
