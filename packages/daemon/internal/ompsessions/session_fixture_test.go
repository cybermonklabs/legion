package ompsessions

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// testSession runs a test's direct control statements on the session without exposing the driver
// connection to production callers. A SET without LOCAL persists across the control transaction.
func testSession(c *Conn) sessionFixture { return sessionFixture{c.c} }

type sessionFixture struct{ conn sessionConnection }

// rawSessionFixture exercises alternative pgx execution modes in tests. The production session
// always dials through platform/pg in describe-exec mode.
type rawSessionFixture struct{ *pgx.Conn }

func (c *rawSessionFixture) TxStatus() byte { return c.PgConn().TxStatus() }
func (c *rawSessionFixture) PID() uint32    { return c.PgConn().PID() }
func (c *rawSessionFixture) Reopen(ctx context.Context) error {
	config := c.Config()
	config.OnNotification = nil
	next, err := pgx.ConnectConfig(ctx, config)
	if err == nil {
		c.Conn = next
	}
	return err
}

type fixtureBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type fixtureQueryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type fixtureSession interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
	PID() uint32
}

type directFixture struct{ *pgx.Conn }

func (c directFixture) PID() uint32 { return c.Conn.PgConn().PID() }

func (c sessionFixture) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.conn.BeginTx(ctx, options)
}

func (c sessionFixture) PID() uint32 { return c.conn.PID() }

func (c sessionFixture) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx, err := c.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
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
	return &sessionFixtureRows{Rows: rows, tx: tx, ctx: ctx}, nil
}

func (c sessionFixture) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx, err := c.conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return sessionFixtureRow{err: err}
	}
	return sessionFixtureRow{row: tx.QueryRow(ctx, sql, args...), tx: tx, ctx: ctx}
}

type sessionFixtureRow struct {
	row pgx.Row
	tx  pgx.Tx
	ctx context.Context
	err error
}

func (r sessionFixtureRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.tx.Rollback(context.WithoutCancel(r.ctx))
	if err := r.row.Scan(dest...); err != nil {
		return err
	}
	return r.tx.Commit(r.ctx)
}

type sessionFixtureRows struct {
	pgx.Rows
	tx  pgx.Tx
	ctx context.Context
	err error
}

func (r *sessionFixtureRows) Close() {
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

func (r *sessionFixtureRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.Close()
	return false
}

func (r *sessionFixtureRows) Err() error {
	if r.err != nil {
		return r.err
	}
	return r.Rows.Err()
}
