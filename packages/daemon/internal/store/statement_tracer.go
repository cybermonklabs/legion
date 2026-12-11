package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// StatementObserver receives one observation for each statement pgx reports.
type StatementObserver func(ctx context.Context, sql string, took time.Duration, err error)

type StatementTracer struct{ observers []StatementObserver }

type statementTraceKey struct{ tracer *StatementTracer }
type statementTrace struct {
	sql   string
	start time.Time
}

type batchTrace struct{ last time.Time }

func NewStatementTracer(observers ...StatementObserver) *StatementTracer {
	return &StatementTracer{observers: observers}
}

func (t *StatementTracer) observe(ctx context.Context, sql string, start time.Time, err error) {
	elapsed := time.Since(start)
	for _, observer := range t.observers {
		if observer != nil {
			observer(ctx, sql, elapsed, err)
		}
	}
}

func (t *StatementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{t}, statementTrace{data.SQL, time.Now()})
}
func (t *StatementTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if trace, ok := ctx.Value(statementTraceKey{t}).(statementTrace); ok {
		t.observe(ctx, trace.sql, trace.start, data.Err)
	}
}
func (t *StatementTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{t}, &batchTrace{last: time.Now()})
}

func (t *StatementTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace, ok := ctx.Value(statementTraceKey{t}).(*batchTrace)
	if !ok {
		return
	}
	// A batch starts before its results are read. Consecutive intervals include
	// client result-consumption time, but count the batch's elapsed time once.
	t.observe(ctx, data.SQL, trace.last, data.Err)
	trace.last = time.Now()
}
func (t *StatementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
func (t *StatementTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{t}, statementTrace{"COPY " + data.TableName.Sanitize(), time.Now()})
}
func (t *StatementTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	if trace, ok := ctx.Value(statementTraceKey{t}).(statementTrace); ok {
		t.observe(ctx, trace.sql, trace.start, data.Err)
	}
}

var _ pgx.QueryTracer = (*StatementTracer)(nil)
var _ pgx.BatchTracer = (*StatementTracer)(nil)
var _ pgx.CopyFromTracer = (*StatementTracer)(nil)
