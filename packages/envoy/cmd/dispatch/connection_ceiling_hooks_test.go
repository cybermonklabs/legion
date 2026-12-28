//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

func requireProductionPools(t *testing.T, budget int, why string) {
	t.Helper()
	if budget == 0 {
		return
	}
	t.Fatalf("%s, so it needs production's pool sizes. The Postgres this test binary meets allows fewer than "+
		"testlimits.FullSizeServerConnections=%d beyond its superuser reserve, where testlimits.PoolBudget "+
		"answers a budget of %d connections. Run it against a server that allows "+
		"%d beyond its reserve, as the Bazel PostgreSQL fixture does.",
		why, testlimits.FullSizeServerConnections, budget, testlimits.FullSizeServerConnections)
}
