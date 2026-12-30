//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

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
