//go:build testhooks

package apitest

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type SweepQueryTrace struct {
	Match func(context.Context, string) bool
	Start func(string)
	End   func(string, pgx.TraceQueryEndData)
}

func (tr *SweepQueryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.TrimSpace(data.SQL)
	if !tr.Match(ctx, sql) {
		return ctx
	}
	if tr.Start != nil {
		tr.Start(sql)
	}
	if tr.End != nil {
		return context.WithValue(ctx, tr, sql)
	}
	return ctx
}

func (tr *SweepQueryTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(tr).(string); ok {
		tr.End(sql, data)
	}
}

type StopAfterSweep struct {
	duty.Leases
	Stop context.CancelFunc
	used bool
}

func (l *StopAfterSweep) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if l.used {
		l.Stop()
		return nil, context.Canceled
	}
	l.used = true
	return l.Leases.Acquire(ctx)
}

const SeedExpiredSweepKeys = `
	insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
	select 'alice', 'sweep-' || n, 'digest', 'POST', '/api/v1/issues', now() - interval '2 days'
	from generate_series(1, $1) n`
