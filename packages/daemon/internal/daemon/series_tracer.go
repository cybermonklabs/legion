package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type joinedTracer struct{ first, second pgx.QueryTracer }

func (t joinedTracer) TraceQueryStart(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	ctx = t.first.TraceQueryStart(ctx, c, d)
	if t.second != nil {
		ctx = t.second.TraceQueryStart(ctx, c, d)
	}
	return ctx
}
func (t joinedTracer) TraceQueryEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryEndData) {
	if t.second != nil {
		t.second.TraceQueryEnd(ctx, c, d)
	}
	t.first.TraceQueryEnd(ctx, c, d)
}
func (t joinedTracer) TraceBatchStart(ctx context.Context, c *pgx.Conn, d pgx.TraceBatchStartData) context.Context {
	if tr, ok := t.first.(pgx.BatchTracer); ok {
		ctx = tr.TraceBatchStart(ctx, c, d)
	}
	if tr, ok := t.second.(pgx.BatchTracer); ok {
		ctx = tr.TraceBatchStart(ctx, c, d)
	}
	return ctx
}
func (t joinedTracer) TraceBatchQuery(ctx context.Context, c *pgx.Conn, d pgx.TraceBatchQueryData) {
	if tr, ok := t.first.(pgx.BatchTracer); ok {
		tr.TraceBatchQuery(ctx, c, d)
	}
	if tr, ok := t.second.(pgx.BatchTracer); ok {
		tr.TraceBatchQuery(ctx, c, d)
	}
}
func (t joinedTracer) TraceBatchEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceBatchEndData) {
	if tr, ok := t.second.(pgx.BatchTracer); ok {
		tr.TraceBatchEnd(ctx, c, d)
	}
	if tr, ok := t.first.(pgx.BatchTracer); ok {
		tr.TraceBatchEnd(ctx, c, d)
	}
}
func (t joinedTracer) TraceCopyFromStart(ctx context.Context, c *pgx.Conn, d pgx.TraceCopyFromStartData) context.Context {
	if tr, ok := t.first.(pgx.CopyFromTracer); ok {
		ctx = tr.TraceCopyFromStart(ctx, c, d)
	}
	if tr, ok := t.second.(pgx.CopyFromTracer); ok {
		ctx = tr.TraceCopyFromStart(ctx, c, d)
	}
	return ctx
}
func (t joinedTracer) TraceCopyFromEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceCopyFromEndData) {
	if tr, ok := t.second.(pgx.CopyFromTracer); ok {
		tr.TraceCopyFromEnd(ctx, c, d)
	}
	if tr, ok := t.first.(pgx.CopyFromTracer); ok {
		tr.TraceCopyFromEnd(ctx, c, d)
	}
}
