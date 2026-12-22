package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// SessionStoreConn is a dialled connection to the session database, counted in ClassSessions
// outside the pool while it is open. Its holder serializes its calls, Reopen included, as it does
// a pgx connection's.
type SessionStoreConn struct {
	conn   *Conn
	counts *Counts
}

// DialSessionStore opens a connection to the session database from config, counted in counts,
// which is nil for a caller that holds no daemon pool (the CLI and the launcher).
//
// Each statement after a transaction's opening is sent as pgx's QueryExecModeDescribeExec: the
// extended protocol with the statement's arguments bound, through the unnamed prepared statement,
// described afresh on each run. The client names no prepared statement, because a PgBouncer pool
// with max_prepared_statements keeps a client's statement name after the server refused its Parse
// (1.25.2 does, measured in CI's left-setting test: a Written whose Parse met no table, 42P01, left
// its name, and the next Written of the same text was refused FATAL, "prepared statement name is
// already in use", 08P01). With pgx's default, a statement cache that names each statement after
// its text, that refusal ends the client's connection, and the client closes a server connection
// it could have used. The unnamed statement is the server's own and no pool tracks it. The opening
// itself is one simple-protocol message whatever the mode (BeginTx sends TxOptions.BeginQuery
// through Exec with no arguments).
func DialSessionStore(ctx context.Context, config *pgx.ConnConfig, counts *Counts) (*SessionStoreConn, error) {
	config = config.Copy()
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	conn, err := Dial(ctx, config, ClassSessions, counts)
	if err != nil {
		return nil, err
	}
	return &SessionStoreConn{conn: conn, counts: counts}, nil
}

// BeginTx opens a transaction on the connection, a write included: the session database holds no
// project's data, so no leader gate guards it (Conn.BeginTx refuses a write on the daemon's).
func (c *SessionStoreConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.conn.conn.BeginTx(ctx, options)
}

// TxStatus is the transaction status the server last reported.
func (c *SessionStoreConn) TxStatus() byte { return c.conn.TxStatus() }

// PID is the server backend's process ID.
func (c *SessionStoreConn) PID() uint32 { return c.conn.PID() }

// ServerVersion is the server_version the server reported when this connection started.
func (c *SessionStoreConn) ServerVersion() string { return c.conn.ServerVersion() }

// IsClosed reports whether the connection is closed.
func (c *SessionStoreConn) IsClosed() bool { return c.conn.IsClosed() }

// Config returns a copy of the connection's configuration.
func (c *SessionStoreConn) Config() *pgx.ConnConfig { return c.conn.Config() }

// Close closes the connection and counts it out.
func (c *SessionStoreConn) Close(ctx context.Context) error { return c.conn.Close(ctx) }

var errSessionStillOpen = errors.New("platform/pg: a live session-store connection is not opened again")

// Reopen puts a new connection, dialled from the closed one's configuration and counted in the
// same counts, in place of a connection that is closed. A failed dial leaves the closed connection
// in place, for the caller's next try.
func (c *SessionStoreConn) Reopen(ctx context.Context) error {
	if !c.conn.IsClosed() {
		return errSessionStillOpen
	}
	config := c.Config()
	// pgx put the closed connection's own notification buffer here when it opened it, which would
	// keep that connection, and each one before it, reachable from the new one.
	config.OnNotification = nil
	next, err := Dial(ctx, config, ClassSessions, c.counts)
	if err != nil {
		return err
	}
	// IsClosed has already counted the closed connection out; release runs once, so this only
	// keeps the count right should that check change.
	c.conn.release()
	c.conn = next
	return nil
}
