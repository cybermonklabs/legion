//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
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

func SweepsCutOff(t *testing.T, logged *LogBuffer) []string {
	t.Helper()
	var named []string
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if accesslogtest.Field(line, "msg") == core.SweepCutOffLineForTest {
			named = append(named, accesslogtest.Field(line, "sweep"))
		}
	}
	return named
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

const SeedExpiredInvocationSteps = `
	with calls as (
		insert into request_invocations (login, invocation_id, generation, digest, created_at)
		select 'alice', 'call-' || n, gen_random_uuid(), repeat('a', 64), now() - interval '25 hours'
		from generate_series(1, 2) n returning login, generation
	), steps as (
		select login, generation, 'step-' || n as step_key, '/' || generation || '/step-' || n as physical_key
		from calls, generate_series(1, $1::int / 2) n
	), keys as (
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		select login, physical_key, 'digest', 'POST', '/api/v2/issues' from steps
	)
	insert into request_invocation_steps (login, generation, step_key, physical_key)
	select login, generation, step_key, physical_key from steps`
