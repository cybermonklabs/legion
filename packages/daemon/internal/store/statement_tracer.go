package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// StatementObserver receives one observation for each statement pgx reports.
type StatementObserver func(ctx context.Context, sql string, took time.Duration, err error)

type StatementTracer struct { observers []StatementObserver }

type statementTraceKey struct{}
type statementTrace struct { sql string; start time.Time }

func NewStatementTracer(observers ...StatementObserver) *StatementTracer {
	return &StatementTracer{observers: observers}
}

func (t *StatementTracer) observe(ctx context.Context, sql string, start time.Time, err error) {
	elapsed := time.Since(start)
	for _, observer := range t.observers {
		if observer != nil { observer(ctx, sql, elapsed, err) }
	}
}

func (t *StatementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{}, statementTrace{data.SQL, time.Now()})
}
func (t *StatementTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if trace, ok := ctx.Value(statementTraceKey{}).(statementTrace); ok { t.observe(ctx, trace.sql, trace.start, data.Err) }
}
func (t *StatementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{}, statementTrace{start: time.Now()})
}
func (t *StatementTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	start := data.ReadStartTime
	if start.IsZero() { if trace, ok := ctx.Value(statementTraceKey{}).(statementTrace); ok { start = trace.start } else { start = time.Now() } }
	t.observe(ctx, data.SQL, start, data.Err)
}
func (t *StatementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
func (t *StatementTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{}, statementTrace{"COPY " + data.TableName.Sanitize(), time.Now()})
}
func (t *StatementTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if trace, ok := ctx.Value(statementTraceKey{}).(statementTrace); ok { t.observe(ctx, trace.sql, trace.start, data.Err) }
}

var _ pgx.QueryTracer = (*StatementTracer)(nil)
var _ pgx.BatchTracer = (*StatementTracer)(nil)
var _ pgx.CopyFromTracer = (*StatementTracer)(nil)
