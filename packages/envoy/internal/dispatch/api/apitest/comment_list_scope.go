//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type unnamedBatch struct{}

type unnamedBatches struct{ store.Conn }

func (c unnamedBatches) SendTxBatchUnnamed(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) pgx.BatchResults {
	return c.Conn.SendTxBatchUnnamed(context.WithValue(ctx, unnamedBatch{}, batch), tx, batch)
}

// KeepUnnamedBatches puts each batch that a pool sends with SendTxBatchUnnamed in the context of its
// trace. The pool gives its tracer the texts of such a batch without their arguments, and
// SentArguments reads them from here.
func KeepUnnamedBatches(inner store.Conn) store.Conn { return unnamedBatches{Conn: inner} }

// SentArguments are the arguments of one statement of a batch that a tracer was given.
func SentArguments(ctx context.Context, traced *pgx.Batch, index int) []any {
	queued := traced.QueuedQueries[index]
	sent, ok := ctx.Value(unnamedBatch{}).(*pgx.Batch)
	if !ok || sent.Len() != traced.Len() || sent.QueuedQueries[index].SQL != queued.SQL {
		return queued.Arguments
	}
	return sent.QueuedQueries[index].Arguments
}

type ListReadStatements struct {
	mu   sync.Mutex
	sent []ListReadStatement
}

type ListReadStatement struct {
	Sql  string
	Args []any
}

func (r *ListReadStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(CountedRead{}) != nil {
		r.mu.Lock()
		r.sent = append(r.sent, ListReadStatement{Sql: data.SQL, Args: slices.Clone(data.Args)})
		r.mu.Unlock()
	}
	return ctx
}

func (r *ListReadStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *ListReadStatements) Take() []ListReadStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}
