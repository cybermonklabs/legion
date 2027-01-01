//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func ExpireStoredRoster(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	if _, err := api.ServerDepsForTest(served).Store.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("expire the stored listener answer: %v", err)
	}
}
