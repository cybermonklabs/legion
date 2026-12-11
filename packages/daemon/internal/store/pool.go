package store

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Pool keeps the fact turn beside the daemon's Postgres pool.
type Pool struct {
	pg       *pg.Pool
	factTurn chan struct{}
}

func wrapPool(p *pg.Pool) *Pool { return &Pool{pg: p, factTurn: make(chan struct{}, 1)} }

// NewPool wraps a pgx pool with the daemon's guard and argument rule.
func NewPool(raw *pgxpool.Pool) *Pool { return wrapPool(pg.Wrap(raw)) }

// PG returns the Postgres layer underlying the store.
func (p *Pool) PG() *pg.Pool { return p.pg }

// PG returns the Postgres layer underlying the store.
func (s *Store) PG() *pg.Pool { return s.pool.pg }

// ForConcurrentWorker gives a worker its own connection mark and no transaction scope.
func ForConcurrentWorker(ctx context.Context) context.Context { return pg.ForConcurrentWorker(ctx) }

// FactTurn lets one fact at a time wait for the database's fact lock.
func (p *Pool) FactTurn(ctx context.Context) (func(), error) {
	select {
	case p.factTurn <- struct{}{}:
		return sync.OnceFunc(func() { <-p.factTurn }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Pool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	return p.pg.BeginRaw(ctx, options)
}

func (p *Pool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.pg.QueryText(ctx, sql, args...)
}

func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.pg.QueryRowText(ctx, sql, args...)
}

func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.pg.ExecText(ctx, sql, args...)
}

func (p *Pool) acquire(ctx context.Context) (*pgxpool.Conn, func(), error) {
	return p.pg.Acquire(ctx)
}

func (p *Pool) Ping(ctx context.Context) error { return p.pg.Ping(ctx) }
func (p *Pool) Close()                         { p.pg.Close() }
func (p *Pool) Reset()                         { p.pg.Reset() }
func (p *Pool) Config() *pgxpool.Config        { return p.pg.Config() }
