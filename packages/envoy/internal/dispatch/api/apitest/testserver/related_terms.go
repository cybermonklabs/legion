//go:build testhooks

package testserver

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RefreshTermStats(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	return RefreshTermStatsPass(t, database, project).Items
}

func AwaitTermStatsRefresh(t *testing.T, srv *api.ServerForTest, project string) {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("the end of the refresh of %s's statistics", project), api.ServerTermStatsForTest(srv).DoChan(project, func() (any, error) { return nil, nil }))
}
