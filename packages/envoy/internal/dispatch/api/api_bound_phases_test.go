package api

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type apiBoundPhaseEvent struct {
	At, Deadline, ReadStart time.Time
	Kind, Request, SQL      string
	Limit                   string
	PID                     uint32
	Pool                    *pgxpool.Pool
	Start                   int
	Bound                   bool
	Err, ContextErr, Cause  error
}

type apiBoundPhases struct {
	mu      sync.Mutex
	events  []apiBoundPhaseEvent
	started time.Time
	joined  chan struct{}
}

type apiBoundRequestKey struct{}
type apiBoundQueryKey struct{}
type apiBoundBatchKey struct{}
type apiBoundAcquireKey struct{}

func (p *apiBoundPhases) add(ctx context.Context, event apiBoundPhaseEvent) int {
	if event.At.IsZero() {
		event.At = time.Now()
	}
	event.Start--
	if ctx != nil {
		event.Deadline, _ = ctx.Deadline()
		event.Bound = underTransactionBound(ctx)
		event.ContextErr, event.Cause = ctx.Err(), context.Cause(ctx)
		event.Request, _ = ctx.Value(apiBoundRequestKey{}).(string)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := len(p.events)
	p.events = append(p.events, event)
	return i
}

func (p *apiBoundPhases) mark(kind string) {
	if p != nil {
		p.add(nil, apiBoundPhaseEvent{Kind: kind})
	}
}

func (p *apiBoundPhases) markAt(kind string, at time.Time) {
	p.add(nil, apiBoundPhaseEvent{Kind: kind, At: at})
}

func (p *apiBoundPhases) rollback(kind string, ctx context.Context, tx pgx.Tx) error {
	p.add(ctx, apiBoundPhaseEvent{Kind: kind + "_call"})
	err := tx.Rollback(ctx)
	p.add(ctx, apiBoundPhaseEvent{Kind: kind + "_return", Err: err})
	return err
}

func (p *apiBoundPhases) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), apiBoundRequestKey{}, r.Method+" "+r.URL.Path)
		p.add(ctx, apiBoundPhaseEvent{Kind: "serve_http_enter"})
		defer func() { p.add(ctx, apiBoundPhaseEvent{Kind: "serve_http_return"}) }()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func apiBoundPID(conn *pgx.Conn) uint32 {
	if conn == nil {
		return 0
	}
	return conn.PgConn().PID()
}

func apiBoundLimit(sql string, args []any) string {
	if sql == `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)` && len(args) == 1 {
		limit, _ := args[0].(string)
		return limit
	}
	return ""
}

func (p *apiBoundPhases) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	i := p.add(ctx, apiBoundPhaseEvent{Kind: "db_query_start", PID: apiBoundPID(conn), SQL: data.SQL, Limit: apiBoundLimit(data.SQL, data.Args)})
	return context.WithValue(ctx, apiBoundQueryKey{}, i)
}

func (p *apiBoundPhases) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	i, ok := ctx.Value(apiBoundQueryKey{}).(int)
	if ok {
		p.add(ctx, apiBoundPhaseEvent{Kind: "db_query_end", PID: apiBoundPID(conn), Start: i + 1, Err: data.Err})
	}
}

func (p *apiBoundPhases) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	i := p.add(ctx, apiBoundPhaseEvent{Kind: "db_batch_start", PID: apiBoundPID(conn)})
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			p.add(ctx, apiBoundPhaseEvent{Kind: "db_batch_queued", PID: apiBoundPID(conn), Start: i + 1, SQL: query.SQL, Limit: apiBoundLimit(query.SQL, query.Arguments)})
		}
	}
	return context.WithValue(ctx, apiBoundBatchKey{}, i)
}

func (p *apiBoundPhases) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	i, ok := ctx.Value(apiBoundBatchKey{}).(int)
	if ok {
		p.add(ctx, apiBoundPhaseEvent{Kind: "db_batch_statement_end", PID: apiBoundPID(conn), Start: i + 1, SQL: data.SQL, ReadStart: data.ReadStartTime, Err: data.Err})
	}
}

func (p *apiBoundPhases) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	i, ok := ctx.Value(apiBoundBatchKey{}).(int)
	if ok {
		p.add(ctx, apiBoundPhaseEvent{Kind: "db_batch_end", PID: apiBoundPID(conn), Start: i + 1, Err: data.Err})
	}
}

func (p *apiBoundPhases) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	i := p.add(ctx, apiBoundPhaseEvent{Kind: "db_acquire_start", Pool: pool})
	return context.WithValue(ctx, apiBoundAcquireKey{}, i)
}

func (p *apiBoundPhases) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	i, ok := ctx.Value(apiBoundAcquireKey{}).(int)
	if ok {
		p.add(ctx, apiBoundPhaseEvent{Kind: "db_acquire_end", Pool: pool, PID: apiBoundPID(data.Conn), Start: i + 1, Err: data.Err})
	}
}

func (p *apiBoundPhases) publish(t *testing.T) {
	t.Helper()
	if p.joined != nil {
		select {
		case <-p.joined:
		default:
			t.Logf("api_bound_phases case=%q withheld=true reason=request_not_joined", t.Name())
			return
		}
	}
	p.mu.Lock()
	events := p.events
	p.events = nil
	p.mu.Unlock()
	t.Logf("api_bound_phases case=%q original_outcome_decided=true origin=%s events=%d", t.Name(), p.started.Format(time.RFC3339Nano), len(events))
	for i, event := range events {
		var origin time.Time
		if event.Bound && !event.Deadline.IsZero() {
			origin = event.Deadline.Add(-serverTransactionBound)
		}
		t.Logf("api_bound_phase i=%d at=%s offset_ns=%d kind=%q request=%q pid=%d pool=%p start=%d bound=%t deadline=%s bounded_origin=%s read_start=%s sql=%q limit=%q err=%v context_err=%v cause=%v",
			i, event.At.Format(time.RFC3339Nano), event.At.Sub(p.started).Nanoseconds(), event.Kind, event.Request, event.PID, event.Pool, event.Start, event.Bound,
			event.Deadline.Format(time.RFC3339Nano), origin.Format(time.RFC3339Nano), event.ReadStart.Format(time.RFC3339Nano), event.SQL, event.Limit, event.Err, event.ContextErr, event.Cause)
	}
}
