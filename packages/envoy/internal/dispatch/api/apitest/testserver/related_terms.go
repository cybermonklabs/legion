//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RefreshTermStats(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	return RefreshTermStatsPass(t, database, project).Items
}
