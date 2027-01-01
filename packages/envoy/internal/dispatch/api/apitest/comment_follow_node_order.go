//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SingleConnectionBackend(t *testing.T, ctx context.Context, single *store.Store) uint32 {
	t.Helper()
	var pid uint32
	if err := single.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of the call's connection: %v", err)
	}
	return pid
}
