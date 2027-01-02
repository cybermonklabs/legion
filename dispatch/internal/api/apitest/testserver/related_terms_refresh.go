//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/search"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func RefreshTermStatsPass(t *testing.T, database *store.Store, project string) search.SearchTermRefreshForTest {
	t.Helper()
	result, err := search.RefreshSearchTermStats(context.Background(), database.Pool, project)
	if err != nil {
		t.Fatalf("refresh %s's search term statistics: %v", project, err)
	}
	return result
}
