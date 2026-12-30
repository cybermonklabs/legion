//go:build testhooks

package testserver

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

type BetweenTheStagesReads struct {
	Leg   bool
	After string
	Act   func()
	Armed atomic.Bool
	once  sync.Once
	Acted chan struct{}
}

func (h *BetweenTheStagesReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.Armed.Load() {
		return ctx
	}
	if h.After != "" {
		return context.WithValue(ctx, apitest.RelatedMatchKey{}, data.SQL == h.After)
	}
	switch data.SQL {
	case core.RelatedKeywordMatchesQueryForTest:
		if !h.Leg {
			return context.WithValue(ctx, apitest.RelatedMatchKey{}, true)
		}
		_, _ = testwait.ReceiveInHelper("betweenTheStagesReads", "the cross-project leg to read its grants", h.Acted)
	case core.RelatedOtherProjectsSQLForTest:
		if h.Leg {
			h.Run()
		}
	}
	return ctx
}

func (h *BetweenTheStagesReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if match, _ := ctx.Value(apitest.RelatedMatchKey{}).(bool); match {
		h.Run()
	}
}

func (h *BetweenTheStagesReads) Run() {
	h.once.Do(func() {
		h.Act()
		h.Armed.Store(false)
		close(h.Acted)
	})
}

func (h *BetweenTheStagesReads) RequireActed(t *testing.T, what string, taken *error) {
	t.Helper()
	select {
	case <-h.Acted:
	default:
		t.Fatalf("%s: nothing was taken from %s between the check's two reads of its grants", what, apitest.SnapshotReader)
	}
	if *taken != nil {
		t.Fatalf("%s: take %s from %s: %v", what, apitest.PrivateTestProject, apitest.SnapshotReader, *taken)
	}
}
