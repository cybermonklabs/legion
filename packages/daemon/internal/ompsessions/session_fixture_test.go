package ompsessions

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// rawSession is a test's own pgx connection in a Conn, which tracedConn and the other test
// constructors open with a tracer or a dial of their own. A test reads that connection's backend
// with statements of its own outside the client's transactions (raw). Reopen opens the next one
// from its configuration, as pg.SessionStoreConn's does, so the Conn keeps the rawSession.
type rawSession struct{ *pgx.Conn }

func (s *rawSession) TxStatus() byte        { return s.PgConn().TxStatus() }
func (s *rawSession) ServerVersion() string { return s.PgConn().ParameterStatus("server_version") }

func (s *rawSession) Reopen(ctx context.Context) error {
	config := s.Config()
	config.OnNotification = nil
	next, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	s.Conn = next
	return nil
}

// rawConn is a Conn over a pgx connection a test opened.
func rawConn(conn *pgx.Conn) *Conn { return &Conn{c: &rawSession{conn}} }

// raw is the pgx connection that a Conn a test built over its own connection (rawConn) holds now.
func raw(conn *Conn) *pgx.Conn { return conn.c.(*rawSession).Conn }

// backendPID is the backend process ID of the connection conn holds now.
func backendPID(conn *Conn) uint32 { return conn.c.(interface{ PID() uint32 }).PID() }

// testSession runs a test's own statements on conn's connection, each in a transaction of its own,
// so a Conn that ConnectURL opened, whose pgx connection the test cannot reach, takes them too. A
// session SET, one without LOCAL, stays on the connection after the transaction.
func testSession(conn *Conn) sessionFixture { return sessionFixture{conn.c} }

type sessionFixture struct{ conn sessionConnection }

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
