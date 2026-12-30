//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

const SchemaCommentBody = ":::callout{#c1}\nInside the callout.\n:::\n"

type CommentSchemaInstalls struct {
	mu      sync.Mutex
	Match   string
	Install func()
}

func (i *CommentSchemaInstalls) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	match := i.Match
	if match == "" {
		match = "from comments\n"
	}
	if ctx.Value(CountedRead{}) == nil || !strings.Contains(data.SQL, match) {
		return ctx
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.Install != nil {
		i.Install()
	}
	return ctx
}

func (*CommentSchemaInstalls) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (i *CommentSchemaInstalls) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		i.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}

func (*CommentSchemaInstalls) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*CommentSchemaInstalls) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
