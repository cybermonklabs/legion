//go:build basebuild || e2e

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func emptyOfEarlierBuild(t *testing.T, binary string) string {
	t.Helper()
	databaseURL := storetest.Empty(t)
	releaseProcessExit(t, cmdtest.Start(t, "the earlier build's migrate", dispatchCommand(t, binary, migrateEnv(t, databaseURL), "migrate")), 0)
	storetest.FinishOlderUpkeepRemoval(t, databaseURL)
	return databaseURL
}
