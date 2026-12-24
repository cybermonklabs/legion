//go:build testhooks

package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func testHookAgentStream() agentstream.Source {
	slog.Info("dispatch: agent conversation relay served from the test hook")
	return agentstream.NewMemory()
}

func applyStagedSetting(boot bootConfig) {
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn(createStagedLine, "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
}

func applyCoverageSettings(boot bootConfig) {
	if boot.CoverageFillTimeout > 0 {
		embedqueue.ShortenCoverageFillTimeoutForTest(boot.CoverageFillTimeout)
	}
	if boot.CoverageFillBackoff > 0 {
		embedqueue.ShortenCoverageBackoffForTest(boot.CoverageFillBackoff)
	}
	if boot.CoverageStatementTimeout > 0 {
		embedqueue.ShortenCoverageBoundForTest(boot.CoverageStatementTimeout)
	}
	if boot.CoverageFillFailures > 0 {
		embedqueue.FailCoverageFillsForTest(boot.CoverageFillFailures)
	}
}

func applyMigrateRetryBudget(database *store.Store, boot bootConfig) {
	if boot.MigrateTestRetryBudget != 0 {
		database.SetLockingRetryBudgetForTest(boot.MigrateTestRetryBudget)
	}
}
