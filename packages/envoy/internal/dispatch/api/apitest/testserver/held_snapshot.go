//go:build testhooks

package testserver

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type HeldSnapshot struct {
	Armed atomic.Bool
	Act   func()
}

func (*HeldSnapshot) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*HeldSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*HeldSnapshot) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

var heldInboxStatement = AskStatementFor(asks.Reader{Snoozes: "alice"}, asks.Waiting(nil, "", nil, false))

var heldStatements = map[string]bool{
	heldInboxStatement: true, refs.ReadPastHiddenParents(heldInboxStatement): true, asks.SnapshotTime: true,
}

func (h *HeldSnapshot) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if heldStatements[data.SQL] && h.Armed.CompareAndSwap(true, false) {
		h.Act()
	}
}

func (*HeldSnapshot) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
