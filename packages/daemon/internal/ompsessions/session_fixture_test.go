package ompsessions

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// raw is the pgx connection a Conn dialled with a tracer (tracedConn) holds now, for a test's own
// statements outside the client's transactions: the connection that tracer saw open last, which a
// reopen replaces.
func raw(conn *Conn) *pgx.Conn {
	trace, ok := conn.c.Config().Tracer.(*tracer)
	if !ok || trace.current() == nil {
		panic("raw: the Conn was not dialled with a tracer that saw it open")
	}
	return trace.current()
}

// backendPID is the backend process ID of the connection conn holds now.
func backendPID(conn *Conn) uint32 { return conn.c.PID() }

// testSession runs a test's own statements on conn's connection, each in a transaction of its own,
// so a Conn that ConnectURL opened, whose pgx connection the test cannot reach, takes them too. A
// session SET, one without LOCAL, stays on the connection after the transaction.
func testSession(conn *Conn) sessionFixture { return sessionFixture{conn.c} }

type sessionFixture struct{ conn *pg.SessionStoreConn }

func (c sessionFixture) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx, err := c.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		return tag, err
	}
	return tag, tx.Commit(ctx)
}

func (c sessionFixture) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx, err := c.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, err
	}
	return &fixtureRows{Rows: rows, tx: tx, ctx: ctx}, nil
}

func (c sessionFixture) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx, err := c.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fixtureRow{err: err}
	}
	return fixtureRow{row: tx.QueryRow(ctx, sql, args...), tx: tx, ctx: ctx}
}

// fixtureRow commits its transaction once it is scanned.
type fixtureRow struct {
	row pgx.Row
	tx  pgx.Tx
	ctx context.Context
	err error
}

func (r fixtureRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer func() { _ = r.tx.Rollback(context.WithoutCancel(r.ctx)) }()
	if err := r.row.Scan(dest...); err != nil {
		return err
	}
	return r.tx.Commit(r.ctx)
}

// fixtureRows commits its transaction once its rows are read or closed.
type fixtureRows struct {
	pgx.Rows
	tx  pgx.Tx
	ctx context.Context
	err error
}

func (r *fixtureRows) Close() {
	if r.tx == nil {
		return
	}
	r.Rows.Close()
	if r.err = r.Rows.Err(); r.err == nil {
		r.err = r.tx.Commit(r.ctx)
	} else {
		_ = r.tx.Rollback(context.WithoutCancel(r.ctx))
	}
	r.tx = nil
}

func (r *fixtureRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *fixtureRows) Err() error {
	if r.err != nil {
		return r.err
	}
	return r.Rows.Err()
}
