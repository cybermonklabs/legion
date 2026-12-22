package store

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Pool keeps the fact gate (FactGate) and the project whose barrier its transactions take
// (UseProject) beside the daemon's Postgres pool.
type Pool struct {
	pg      *pg.Pool
	gate    factGate
	project atomic.Pointer[string]
	// inFlight counts this daemon's own status writes while their writers' calls are active.
	inFlight InFlight
	// issueWriteObserver is installed at boot before scoped project writes begin.
	issueWriteObserver atomic.Pointer[pg.IssueWriteObserver]
}

func wrapPool(p *pg.Pool) *Pool { return &Pool{pg: p} }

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

// UseProject sets the project whose barrier and tree keys the pool's transactions take
// (treelock.Take, which the transaction layer reads through Project). The daemon calls it once at
// boot, before any transaction; a pool with none refuses every barrier.
func (p *Pool) UseProject(project string) { p.project.Store(&project) }

// Project is the project UseProject set, or "".
func (p *Pool) Project() string {
	if project := p.project.Load(); project != nil {
		return *project
	}
	return ""
}

// ObserveIssueWrites sets the observer for scoped writes on this guarded project pool.
// The daemon installs it before serving the project; other pools run no observer.
func (p *Pool) ObserveIssueWrites(observe pg.IssueWriteObserver) {
	if observe == nil {
		p.issueWriteObserver.Store(nil)
		return
	}
	p.issueWriteObserver.Store(&observe)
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
