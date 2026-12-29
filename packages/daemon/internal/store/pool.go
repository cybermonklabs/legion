package store

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Pool struct {
	pg       *pg.Pool
	gate     factGate
	project  atomic.Pointer[string]
	inFlight InFlight
}

func wrapPool(p *pg.Pool) *Pool { return &Pool{pg: p} }

func NewPool(raw *pgxpool.Pool) *Pool { return wrapPool(pg.Wrap(raw)) }

func (p *Pool) PG() *pg.Pool { return p.pg }

func (s *Store) PG() *pg.Pool { return s.pool.pg }

func (p *Pool) InFlight() *InFlight {
	return &p.inFlight
}

func (p *Pool) logger() *slog.Logger {
	return p.pg.Logger()
}

func (p *Pool) UseProject(project string) {
	if p.pg.GateProject() == "" {
		p.project.Store(&project)
	}
}

func (p *Pool) Project() string {
	if project := p.pg.GateProject(); project != "" {
		return project
	}
	if project := p.project.Load(); project != nil {
		return *project
	}
	return ""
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

func (p *Pool) Ping(ctx context.Context) error { return p.pg.Ping(ctx) }
func (p *Pool) Close()                         { p.pg.Close() }
func (p *Pool) Reset()                         { p.pg.Reset() }
func (p *Pool) Config() *pgxpool.Config        { return p.pg.Config() }
