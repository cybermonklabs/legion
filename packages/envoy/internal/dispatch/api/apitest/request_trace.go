//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

type RequestTraceKey struct{}

type requestTraceStatementKey struct{}

type RequestTraceStatement struct {
	Sql               string
	Before, After     byte
	Conn              *pgx.Conn
	Connection        int
	Failed            bool
	Code              string
	Traced            bool
	CallerResolution  bool
	CallerTransaction bool
	LiftedPrepare     bool
}

type RequestTrace struct {
	mu         sync.Mutex
	statements []RequestTraceStatement
	prepared   map[requestTracePrepared]string
}

type requestTracePrepared struct {
	conn *pgx.Conn
	name string
}

type requestTracePrepareKey struct{}

func (RequestTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, requestTracePrepareKey{}, data)
}

func (RequestTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	trace, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !traced || data.Err != nil {
		return
	}
	prepared := ctx.Value(requestTracePrepareKey{}).(pgx.TracePrepareStartData)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.prepared == nil {
		trace.prepared = map[requestTracePrepared]string{}
	}
	trace.prepared[requestTracePrepared{conn: conn, name: prepared.Name}] = prepared.SQL
}

func (trace *RequestTrace) Read() []RequestTraceStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements)
}

type RequestTracer struct{}

func (RequestTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, requestTraceStatementKey{}, RequestTraceStatement{Sql: data.SQL, Before: conn.PgConn().TxStatus()})
}

func (RequestTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(RequestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

type requestTraceBatchKey struct{}

type requestTraceBatch struct {
	before byte
	last   int
}

func (RequestTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if _, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, requestTraceBatchKey{}, &requestTraceBatch{before: conn.PgConn().TxStatus(), last: -1})
}

func (RequestTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, traced := ctx.Value(requestTraceBatchKey{}).(*requestTraceBatch)
	if !traced {
		return
	}
	batch.last = recordRequestTraceStatement(ctx, conn, RequestTraceStatement{Sql: data.SQL, Before: batch.before})
	batch.before = conn.PgConn().TxStatus()
}

func (RequestTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	trace, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !traced {
		return
	}
	batch := ctx.Value(requestTraceBatchKey{}).(*requestTraceBatch)
	// pgx receives ReadyForQuery after the last batch query callback.
	if batch.last >= 0 {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.statements[batch.last].After = conn.PgConn().TxStatus()
	}
}

func (RequestTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if _, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace); !traced {
		return ctx
	}
	statement := RequestTraceStatement{Sql: "insert into " + data.TableName.Sanitize() + " (copy from)", Before: conn.PgConn().TxStatus()}
	return context.WithValue(ctx, requestTraceStatementKey{}, statement)
}

func (RequestTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(RequestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

func recordRequestTraceStatement(ctx context.Context, conn *pgx.Conn, statement RequestTraceStatement) int {
	trace, traced := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !traced {
		return -1
	}
	statement.After = conn.PgConn().TxStatus()
	statement.Conn = conn
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if sql, prepared := trace.prepared[requestTracePrepared{conn: conn, name: statement.Sql}]; prepared {
		statement.Sql = sql
	}
	trace.statements = append(trace.statements, statement)
	return len(trace.statements) - 1
}
