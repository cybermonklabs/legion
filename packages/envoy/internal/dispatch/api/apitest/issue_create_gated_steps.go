//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type heldStatement struct {
	match   string
	When    func(context.Context, *pgx.Conn) bool
	Armed   atomic.Bool
	Reached chan struct{}
	release chan struct{}
	ended   <-chan struct{}
	once    sync.Once
}

type heldStatementKey struct{}

func NewHeldStatement(t *testing.T, match string) *heldStatement {
	held := &heldStatement{match: match, Reached: make(chan struct{}), release: make(chan struct{}), ended: t.Context().Done()}
	testcleanup.Add(t, held.Let)
	return held
}

func (h *heldStatement) Let() { h.once.Do(func() { close(h.release) }) }

func (h *heldStatement) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, h.match) && (h.When == nil || h.When(ctx, conn)) && h.Armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, heldStatementKey{}, true)
	}
	return ctx
}

func (h *heldStatement) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(heldStatementKey{}) == nil {
		return
	}
	close(h.Reached)
	select {
	case <-h.release:
	case <-h.ended:
	}
}
