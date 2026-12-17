package store

import (
	"context"
	"log/slog"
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
	// inFlight counts this daemon's own status writes while their writers' calls are active.
	inFlight InFlight
<<<<<<< ours
||||||| base
	// log is where the pool's refusals (logRefusal), Transact's lines about a commit over the
	// pool (logOf) and the due read's line about a backstop it does not fire (DuePodBackstops) are
	// written, and nil writes them to the process's default logger, as the daemon's are. A test
	// that reads those lines gives its own pool a logger of its own, so it reads its own lines
	// beside tests running in parallel.
	log *slog.Logger
	// refused is the calling stacks that logged a refusal on this pool (logRefusal).
	refused refusalSites
=======
	// log is where the pool's refusals (logRefusal) and Transact's lines about a commit over the
	// pool (logOf) are written, and nil writes them to the process's default logger, as the
	// daemon's are. A test that reads those lines gives its own pool a logger of its own, so it
	// reads its own lines beside tests running in parallel.
	log *slog.Logger
	// refused is the calling stacks that logged a refusal on this pool (logRefusal).
	refused refusalSites
>>>>>>> theirs
}

func wrapPool(p *pg.Pool) *Pool { return &Pool{pg: p, factTurn: make(chan struct{}, 1)} }

// NewPool wraps a pgx pool with the daemon's guard and argument rule.
func NewPool(raw *pgxpool.Pool) *Pool { return wrapPool(pg.Wrap(raw)) }

// PG returns the Postgres layer underlying the store.
func (p *Pool) PG() *pg.Pool { return p.pg }

// PG returns the Postgres layer underlying the store.
func (s *Store) PG() *pg.Pool { return s.pool.pg }

// InFlight is this daemon's registry of its own status writes whose writers' calls are still
// active: a writer holds its write's operation from before it records the write's row until it has
// kept what Dispatch's answer settled, or until its call ends without an answer (InFlight.Begin).
// It does not hold every write whose outcome is unsettled: a write whose call ended with no answer
// that settles it leaves the registry, and its row alone keeps it unresolved. The API, outbox and
// fact handling share it through this pool.
func (p *Pool) InFlight() *InFlight {
	return &p.inFlight
}

// logger is where the pool's lines are written: the Postgres layer's log (pg.Pool.Logger), which
// carries its refusals and Transact's lines about a commit, and the due read's line about a backstop
// it does not fire (DuePodBackstops).
func (p *Pool) logger() *slog.Logger {
	return p.pg.Logger()
}

// FactTurn waits for this pool's turn to apply a fact, which it gives to one caller at a time and
// in the order they asked, and returns the release that hands it to the next; it returns ctx's
// error, holding nothing, once ctx ends first. intake.ApplyFact takes it before it asks for a
// connection and hands it on at its COMMIT. Facts apply one at a time anyway, each holding the
// fact lock (intake.SerializeFacts, a transaction-scoped advisory lock) until it commits, so the
// turn moves their wait out of the pool at a small cost: a fact that follows another at once now
// begins its transaction after the other's COMMIT rather than beside it, about two round trips to
// the server (the BEGIN and the lock) more per back-to-back fact. Without the turn, every fact
// waiting on the lock held a connection while it waited, and a burst of facts larger than the pool
// held every connection, so any other read of the pool queued behind the whole burst. With it, at
// most one fact applied through ApplyFact on each pool waits on the lock: a second daemon process
// on the same database holds a pool and a turn of its own, and so at most one more. The turn is
// also taken by listing reconciliation, so its admission pass reports before another fact begins.
// Other transactions that take the fact lock still hold a connection while waiting on it.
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
