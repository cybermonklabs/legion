package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type SessionStoreConn struct {
	conn   *Conn
	counts *Counts
}

func DialSessionStore(ctx context.Context, config *pgx.ConnConfig, counts *Counts) (*SessionStoreConn, error) {
	config = config.Copy()
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	conn, err := Dial(ctx, config, ClassSessions, counts)
	if err != nil {
		return nil, err
	}
	return &SessionStoreConn{conn: conn, counts: counts}, nil
}

func (c *SessionStoreConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.conn.conn.BeginTx(ctx, options)
}

func (c *SessionStoreConn) TxStatus() byte { return c.conn.TxStatus() }

func (c *SessionStoreConn) PID() uint32 { return c.conn.PID() }

func (c *SessionStoreConn) ServerVersion() string { return c.conn.ServerVersion() }

func (c *SessionStoreConn) IsClosed() bool { return c.conn.IsClosed() }

func (c *SessionStoreConn) Config() *pgx.ConnConfig { return c.conn.Config() }

func (c *SessionStoreConn) Close(ctx context.Context) error { return c.conn.Close(ctx) }

var errSessionStillOpen = errors.New("platform/pg: a live session-store connection is not opened again")

func (c *SessionStoreConn) Reopen(ctx context.Context) error {
	if !c.conn.IsClosed() {
		return errSessionStillOpen
	}
	config := c.Config()
	config.OnNotification = nil
	next, err := Dial(ctx, config, ClassSessions, c.counts)
	if err != nil {
		return err
	}
	c.conn = next
	return nil
}
