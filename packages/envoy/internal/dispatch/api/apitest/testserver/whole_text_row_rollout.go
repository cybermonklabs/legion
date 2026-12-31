//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func ReconcileBlockIndexPass(t *testing.T, deps core.Deps) docs.BlockIndexTick {
	t.Helper()
	service, ok := DocumentServiceOf(deps.Docs)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	tick, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	return tick
}
