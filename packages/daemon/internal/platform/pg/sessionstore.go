package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// SessionStoreConn is a counted, dialled connection to the session database. Its holder serializes
// calls, including Reopen, as it does calls of a pgx connection.
type SessionStoreConn struct {
	conn   *Conn
	counts *Counts
}

// DialSessionStore opens a connection to the session database in describe-exec mode.
func DialSessionStore(ctx context.Context, config *pgx.ConnConfig, counts *Counts) (*SessionStoreConn, error) {
	config = config.Copy()
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	conn, err := Dial(ctx, config, ClassSessions, counts)
	if err != nil {
		return nil, err
	}
	return &SessionStoreConn{conn: conn, counts: counts}, nil
}

// BeginTx opens a transaction on the session connection.
func (c *SessionStoreConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.conn.BeginTx(ctx, options)
}

// TxStatus returns the transaction status last reported by the server.
func (c *SessionStoreConn) TxStatus() byte { return c.conn.TxStatus() }

// PID returns the server backend process ID.
func (c *SessionStoreConn) PID() uint32 { return c.conn.PID() }

// IsClosed reports whether the session connection is closed.
func (c *SessionStoreConn) IsClosed() bool { return c.conn.IsClosed() }

// Config returns a copy of the session connection's configuration.
func (c *SessionStoreConn) Config() *pgx.ConnConfig { return c.conn.Config() }

// Close closes the session connection and counts it out.
func (c *SessionStoreConn) Close(ctx context.Context) error { return c.conn.Close(ctx) }

var errSessionStillOpen = errors.New("platform/pg: cannot reopen a live session-store connection")

// Reopen replaces a closed connection, preserving its configuration and accounting. A failed dial
// leaves the closed connection in place for the caller's next attempt.
func (c *SessionStoreConn) Reopen(ctx context.Context) error {
	if !c.conn.IsClosed() {
		return errSessionStillOpen
	}
	config := c.Config()
	// pgx installs the old connection's notification buffer in this callback.
	config.OnNotification = nil
	c.conn.release()
	next, err := Dial(ctx, config, ClassSessions, c.counts)
	if err != nil {
		return err
	}
	c.conn = next
	return nil
}
