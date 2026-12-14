package pgplan

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Tx is tx measured by m: each statement a store method sends through it, by Exec, Query or
// QueryRow, that reads the relation is measured before it is forwarded, as the tracer measures a
// pool's (the package comment), and a nested transaction (Begin) is measured the same way. A
// Meter given as the tracer of the pool tx came from must not also be handed here, or each
// statement is measured twice.
func (m *Meter) Tx(tx pgx.Tx) pgx.Tx {
	return &meteredTx{Tx: tx, meter: m}
}

type meteredTx struct {
	pgx.Tx
	meter *Meter
}

func (t *meteredTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &meteredTx{Tx: nested, meter: t.meter}, nil
}

func (t *meteredTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	pending := t.meter.before(ctx, t.Tx, 'T', sql, args)
	tag, err := t.Tx.Exec(ctx, sql, args...)
	t.meter.after(ctx, t.Tx, pending, err)
	return tag, err
}

func (t *meteredTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	pending := t.meter.before(ctx, t.Tx, 'T', sql, args)
	rows, err := t.Tx.Query(ctx, sql, args...)
	if err != nil {
		t.meter.after(ctx, t.Tx, pending, err)
		return nil, err
	}
	return &meteredRows{Rows: rows, done: func(err error) { t.meter.after(ctx, t.Tx, pending, err) }}, nil
}

func (t *meteredTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := t.Query(ctx, sql, args...)
	return &meteredRow{rows: rows, err: err}
}

func (t *meteredTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if t.meter.reads(queued.SQL) {
			t.meter.t.Errorf("pgplan: a batch holds a statement that reads %s, which the Meter cannot measure before it is sent:\n%s",
				t.meter.relation, queued.SQL)
		}
	}
	return t.Tx.SendBatch(ctx, batch)
}

// meteredRows tells the Meter a forwarded query ended once its rows close, so the HOT count of a
// write that returns rows is read after the write.
type meteredRows struct {
	pgx.Rows
	done   func(error)
	closed bool
}

func (r *meteredRows) Close() {
	r.Rows.Close()
	if !r.closed {
		r.closed = true
		r.done(r.Rows.Err())
	}
}

func (r *meteredRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

// meteredRow is QueryRow's answer over meteredRows, as pgx's own row is over its rows.
type meteredRow struct {
	rows pgx.Rows
	err  error
}

func (r *meteredRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}
