//go:build testhooks

package testserver

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type AfterTheViewerRead struct {
	Armed     atomic.Bool
	Ran       atomic.Bool
	Act       func()
	Reads     atomic.Int64
	Snapshots atomic.Int64
}

func (h *AfterTheViewerRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, carried := ctx.Value(core.RequestViewerKeyForTest{}).(*core.LazyViewerForTest); carried &&
		(strings.HasPrefix(data.SQL, "begin isolation level repeatable read") || strings.HasPrefix(data.SQL, "begin isolation level serializable")) {
		h.Snapshots.Add(1)
	}
	if apitest.IsViewerResolve(data.SQL) {
		h.Reads.Add(1)
		return context.WithValue(ctx, apitest.ViewerReadKey{}, true)
	}
	return ctx
}

func (h *AfterTheViewerRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(apitest.ViewerReadKey{}).(bool); read && h.Armed.CompareAndSwap(true, false) {
		h.Act()
		h.Ran.Store(true)
	}
}

func (h *AfterTheViewerRead) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}

func (*AfterTheViewerRead) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *AfterTheViewerRead) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func RequireTwoViewerReads(t *testing.T, served *api.ServerForTest, hook *AfterTheViewerRead, what string, send func() int) {
	t.Helper()
	AwaitBackgroundWrites(t, served)
	before := hook.Reads.Load()
	beforeSnapshots := hook.Snapshots.Load()
	code := send()
	AwaitBackgroundWrites(t, served)
	snapshots := hook.Snapshots.Load() - beforeSnapshots
	if reads := hook.Reads.Load() - before; snapshots == 0 || reads != 1+snapshots {
		t.Errorf("%s (status %d) resolved %d times for %d independent snapshots, want one ordinary resolution plus one per snapshot", what, code, reads, snapshots)
	}
}
