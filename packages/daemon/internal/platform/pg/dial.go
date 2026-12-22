package pg

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Conn is a connection dialled outside the pool, which counts in use in its class while it is
// open. It holds its pgx connection unexported: a statement runs on it in a transaction (BeginTx),
// or, where PostgreSQL runs it only outside one, through Exec.
type Conn struct {
	conn    *pgx.Conn
	counter *classCounter
	once    sync.Once
}

// Dial opens a connection outside the pool. The wait lands in the class's histogram whether the
// dial succeeds or fails; a successful connection counts in use until it is closed. A nil counts
// is for a caller that holds no daemon pool, whose connection counts nowhere.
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

// Close closes the connection and counts it out.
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

// ErrDialledWrite refuses a write transaction on a dialled connection (Conn.BeginTx): no opening
// batch begins it, so no leader gate would guard its writes.
var ErrDialledWrite = errors.New("platform/pg: a dialled connection opens read-only transactions only, since no leader gate guards its writes")

// BeginTx opens a read-only transaction on the connection. Before it sends anything it refuses
// options that carry SQL text pgx would send as given (refuseOptionsText), which could open the
// transaction read-write or run a statement after its COMMIT, and a write (ErrDialledWrite).
func (c *Conn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := refuseOptionsText(options); err != nil {
		return nil, err
	}
	if options.AccessMode != pgx.ReadOnly {
		return nil, ErrDialledWrite
	}
	return c.conn.BeginTx(ctx, options)
}

// Exec sends sql on the connection outside any transaction, for a statement PostgreSQL runs only
// there, such as create index concurrently. Any other statement runs in a transaction (BeginTx).
func (c *Conn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return c.conn.Exec(ctx, sql, storableArgs(args)...)
}

// PID is the server backend process ID.
func (c *Conn) PID() uint32 { return c.conn.PgConn().PID() }

// ServerVersion is the server_version reported on connection.
func (c *Conn) ServerVersion() string { return c.conn.PgConn().ParameterStatus("server_version") }

// TxStatus is the transaction status last reported by the server.
func (c *Conn) TxStatus() byte { return c.conn.PgConn().TxStatus() }

// Config returns a copy of the connection's configuration.
func (c *Conn) Config() *pgx.ConnConfig { return c.conn.Config() }
