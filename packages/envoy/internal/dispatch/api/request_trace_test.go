package api

import (
	"context"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

type requestTraceKey struct{}

type requestTraceStatementKey struct{}

type requestTraceStatement struct {
	sql               string
	before, after     byte
	conn              *pgx.Conn
	connection        int
	failed            bool
	code              string
	traced            bool
	callerResolution  bool
	callerTransaction bool
}

type requestTrace struct {
	mu         sync.Mutex
	statements []requestTraceStatement
	prepared   map[requestTracePrepared]string
}

type requestTracePrepared struct {
	conn *pgx.Conn
	name string
}

type requestTracePrepareKey struct{}

func (requestTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, requestTracePrepareKey{}, data)
}

func (requestTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	trace, traced := ctx.Value(requestTraceKey{}).(*requestTrace)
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

func (trace *requestTrace) read() []requestTraceStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements)
}

type requestTracer struct{}

func (requestTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, traced := ctx.Value(requestTraceKey{}).(*requestTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, requestTraceStatementKey{}, requestTraceStatement{sql: data.SQL, before: conn.PgConn().TxStatus()})
}

func (requestTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(requestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

type requestTraceBatchKey struct{}

type requestTraceBatch struct {
	before byte
	last   int
}

func (requestTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if _, traced := ctx.Value(requestTraceKey{}).(*requestTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, requestTraceBatchKey{}, &requestTraceBatch{before: conn.PgConn().TxStatus(), last: -1})
}

func (requestTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, traced := ctx.Value(requestTraceBatchKey{}).(*requestTraceBatch)
	if !traced {
		return
	}
	batch.last = recordRequestTraceStatement(ctx, conn, requestTraceStatement{sql: data.SQL, before: batch.before})
	batch.before = conn.PgConn().TxStatus()
}

func (requestTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	trace, traced := ctx.Value(requestTraceKey{}).(*requestTrace)
	if !traced {
		return
	}
	batch := ctx.Value(requestTraceBatchKey{}).(*requestTraceBatch)
	// pgx receives ReadyForQuery after the last batch query callback.
	if batch.last >= 0 {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.statements[batch.last].after = conn.PgConn().TxStatus()
	}
}

func (requestTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if _, traced := ctx.Value(requestTraceKey{}).(*requestTrace); !traced {
		return ctx
	}
	statement := requestTraceStatement{sql: "insert into " + data.TableName.Sanitize() + " (copy from)", before: conn.PgConn().TxStatus()}
	return context.WithValue(ctx, requestTraceStatementKey{}, statement)
}

func (requestTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(requestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

func recordRequestTraceStatement(ctx context.Context, conn *pgx.Conn, statement requestTraceStatement) int {
	trace, traced := ctx.Value(requestTraceKey{}).(*requestTrace)
	if !traced {
		return -1
	}
	statement.after = conn.PgConn().TxStatus()
	statement.conn = conn
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if sql, prepared := trace.prepared[requestTracePrepared{conn: conn, name: statement.sql}]; prepared {
		statement.sql = sql
	}
	trace.statements = append(trace.statements, statement)
	return len(trace.statements) - 1
}
