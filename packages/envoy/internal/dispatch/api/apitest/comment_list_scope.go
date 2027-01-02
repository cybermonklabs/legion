//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if !ok {
		return queued.Arguments
	}
	for _, one := range sent.QueuedQueries {
		if one.SQL == queued.SQL {
			return one.Arguments
		}
	}
	return []any{fmt.Sprintf("none of the %d statements sent, of %d characters in the last, has the text of the one traced", sent.Len(), len(sent.QueuedQueries[sent.Len()-1].SQL))}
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
