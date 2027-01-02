//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func RefreshTermStats(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	return RefreshTermStatsPass(t, database, project).Items
}
