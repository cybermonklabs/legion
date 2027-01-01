//go:build testhooks

package testserver

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

type HeldSnapshot struct {
	Armed atomic.Bool
	Act   func()
}

func (h *HeldSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == asks.ThreadPageStatements[asks.StateAll] && h.Armed.CompareAndSwap(true, false) {
		h.Act()
	}
	return ctx
}

func (*HeldSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type opensSnapshot struct{}

func (*HeldSnapshot) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool { return query.SQL == apitest.BeginSnapshot }) {
		return context.WithValue(ctx, opensSnapshot{}, true)
	}
	return ctx
}

var heldInboxStatement = AskStatementFor(asks.Reader{Snoozes: "alice"}, asks.Waiting(nil, "", nil, false))

func (h *HeldSnapshot) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if (data.SQL == heldInboxStatement || data.SQL == asks.SnapshotTime) && h.Armed.CompareAndSwap(true, false) {
		h.Act()
	}
}

func (h *HeldSnapshot) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if ctx.Value(opensSnapshot{}) != nil && h.Armed.CompareAndSwap(true, false) {
		h.Act()
	}
}
