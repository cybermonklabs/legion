//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func ScopedReadConnectionSetup(statement storetest.SentStatement) bool {
	return statement.ConnectionFirst && statement.SQL == store.RecordDefaultStatementTimeoutQuery
}

type ScopedCostRequest struct{}

type ScopedCostGuard struct {
	mu        sync.Mutex
	measuring bool
	foreign   []string
}

func (g *ScopedCostGuard) Begin() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.measuring, g.foreign = true, nil
}

func (g *ScopedCostGuard) End() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.measuring = false
	return g.foreign
}

func (g *ScopedCostGuard) note(ctx context.Context, sql string) {
	if ctx.Value(ScopedCostRequest{}) != nil || sql == store.ClearArguments {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.measuring {
		compact := strings.Join(strings.Fields(sql), " ")
		g.foreign = append(g.foreign, compact[:min(len(compact), 160)])
	}
}

func (g *ScopedCostGuard) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.note(ctx, data.SQL)
	return ctx
}

func (*ScopedCostGuard) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (g *ScopedCostGuard) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			g.note(ctx, queued.SQL)
		}
	}
	return ctx
}

func (*ScopedCostGuard) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*ScopedCostGuard) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (g *ScopedCostGuard) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	g.note(ctx, data.SQL)
	return ctx
}

func (*ScopedCostGuard) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

func (g *ScopedCostGuard) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	g.note(ctx, "copy into "+data.TableName.Sanitize())
	return ctx
}

func (*ScopedCostGuard) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}
