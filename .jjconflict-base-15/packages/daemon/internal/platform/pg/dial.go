package pg

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type Conn struct {
	conn    *pgx.Conn
	counter *classCounter
	once    sync.Once
}

func Dial(ctx context.Context, config *pgx.ConnConfig, class Class, counts *Counts) (*Conn, error) {
	var counter *classCounter
	var started time.Time
	if counts != nil {
		counter, _ = counts.of(class)
		started = time.Now()
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if counter != nil {
		counter.observe(time.Since(started))
	}
	if err != nil {
		return nil, err
	}
	if counter != nil {
		counter.inUse.Add(1)
	}
	return &Conn{conn: conn, counter: counter}, nil
}

func (c *Conn) release() {
	c.once.Do(func() {
		if c.counter != nil {
			c.counter.inUse.Add(-1)
		}
	})
}

func (c *Conn) Close(ctx context.Context) error {
	err := c.conn.Close(ctx)
	c.release()
	return err
}

func (c *Conn) IsClosed() bool {
	closed := c.conn.IsClosed()
	if closed {
		c.release()
	}
	return closed
}

var ErrDialledWrite = errors.New("platform/pg: a dialled connection opens read-only transactions only, since no leader gate guards its writes")

func (c *Conn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := refuseOptionsText(options); err != nil {
		return nil, err
	}
	if options.AccessMode != pgx.ReadOnly {
		return nil, ErrDialledWrite
	}
	return c.conn.BeginTx(ctx, options)
}

func (c *Conn) ExecUngated(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn.Exec(ctx, sql, storableArgs(args)...)
}

// Listen subscribes this dedicated connection to channel until it closes.
func (c *Conn) Listen(ctx context.Context, channel string) error {
	_, err := c.conn.Exec(ctx, "listen "+(pgx.Identifier{channel}).Sanitize())
	return err
}

// WaitForNotification waits for a notification on this connection's LISTEN session.
func (c *Conn) WaitForNotification(ctx context.Context) (*pgconn.Notification, error) {
	return c.conn.WaitForNotification(ctx)
}

func (c *Conn) PID() uint32 { return c.conn.PgConn().PID() }

func (c *Conn) ServerVersion() string { return c.conn.PgConn().ParameterStatus("server_version") }

func (c *Conn) TxStatus() byte { return c.conn.PgConn().TxStatus() }

func (c *Conn) Config() *pgx.ConnConfig { return c.conn.Config() }
