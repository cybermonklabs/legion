//go:build testhooks

package apitest

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"
)

type AccessCaseReads struct {
	mu   sync.Mutex
	sent []SentStatement
}

type AccessCaseHandlerStatements struct{}

func (reads *AccessCaseReads) Record(ctx context.Context, sql string, args []any) {
	if ctx.Value(AccessCaseHandlerStatements{}) != nil {
		reads.mu.Lock()
		reads.sent = append(reads.sent, SentStatement{Sql: sql, Args: args})
		reads.mu.Unlock()
	}
}

func (reads *AccessCaseReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	reads.Record(ctx, data.SQL, data.Args)
	return ctx
}

func (reads *AccessCaseReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (reads *AccessCaseReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (reads *AccessCaseReads) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	reads.Record(ctx, data.SQL, data.Args)
}

func (reads *AccessCaseReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (reads *AccessCaseReads) Take() []SentStatement {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	sent := reads.sent
	reads.sent = nil
	return sent
}
