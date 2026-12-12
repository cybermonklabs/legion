package pg

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Conn is a counted connection outside the pool. Its driver connection stays in this package.
type Conn struct {
	conn    *pgx.Conn
	counter *classCounter
	once    sync.Once
	pooled  *pgxpool.Conn
}

// Dial opens a connection in class outside the pool and records its wait and use in counts.
// A nil counts is for a caller without a daemon pool.
func Dial(ctx context.Context, config *pgx.ConnConfig, class Class, counts *Counts) (*Conn, error) {
	var started time.Time
	if counts != nil {
		started = time.Now()
	}
	var conn *pgx.Conn
	var pooled *pgxpool.Conn
	var err error
	if class == ClassHold && counts != nil {
		pooled, err = counts.pool.pool.Acquire(ctx)
		if err == nil {
			conn = pooled.Conn()
		}
	} else {
		conn, err = pgx.ConnectConfig(ctx, config)
	}
	if err != nil {
		return nil, err
	}
	var counter *classCounter
	if counts != nil {
		counter = counts.of(class)
		counter.observe(time.Since(started))
		counter.inUse.Add(1)
	}
	return &Conn{conn: conn, counter: counter, pooled: pooled}, nil
}

func (c *Conn) release() {
	c.once.Do(func() {
		if c.counter != nil {
			c.counter.inUse.Add(-1)
		}
		if c.pooled != nil {
			c.pooled.Release()
			c.pooled = nil
		}
	})
}

// Close closes the connection and counts it out exactly once.
func (c *Conn) Close(ctx context.Context) error {
	err := c.conn.Close(ctx)
	c.release()
	return err
}

// IsClosed reports whether the driver connection is closed.
func (c *Conn) IsClosed() bool {
	closed := c.conn.IsClosed()
	if closed {
		c.release()
	}
	return closed
}

// BeginTx opens a transaction on the connection.
func (c *Conn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return c.conn.BeginTx(ctx, options)
}

// PID is the server backend process ID.
func (c *Conn) PID() uint32 { return c.conn.PgConn().PID() }

// ServerVersion is the server_version reported on connection.
func (c *Conn) ServerVersion() string { return c.conn.PgConn().ParameterStatus("server_version") }

// TxStatus is the transaction status last reported by the server.
func (c *Conn) TxStatus() byte { return c.conn.PgConn().TxStatus() }

// Config returns a copy of the connection configuration.
func (c *Conn) Config() *pgx.ConnConfig { return c.conn.Config().Copy() }
