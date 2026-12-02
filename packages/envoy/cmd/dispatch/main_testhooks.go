//go:build testhooks

package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// testHookAgentStream is the in-process agent conversation source a test hook publishes into, for
// a process with test hooks and no NATS: the e2e harness has no session and no bus to take frames
// from. The production build's twin answers nil.
func testHookAgentStream() agentstream.Source {
	slog.Info("dispatch: agent conversation relay served from the test hook")
	return agentstream.NewMemory()
}

// applyStagedSetting makes a process told to (DISPATCH_TEST_CREATE_STAGED) create the elements its
// manifest stages for the next version. main calls it before the first install of the manifest.
// The production build's twin does nothing.
func applyStagedSetting(boot bootConfig) {
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn("dispatch: this test process creates the elements its block schema stages for the next version", "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
}

// applyCoverageSettings applies the DISPATCH_TEST_COVERAGE_* settings: they shorten the coverage
// counts fill's timeout and the coverage route's bound and make fills fail. main calls it before
// the counts loop starts. The production build's twin does nothing.
func applyCoverageSettings(boot bootConfig) {
	if boot.CoverageFillTimeout > 0 {
		embedqueue.ShortenCoverageFillTimeoutForTest(boot.CoverageFillTimeout)
	}
	if boot.CoverageStatementTimeout > 0 {
		embedqueue.ShortenCoverageBoundForTest(boot.CoverageStatementTimeout)
	}
	if boot.CoverageFillFailures > 0 {
		embedqueue.FailCoverageFillsForTest(boot.CoverageFillFailures)
	}
}

// documentTestHooks turns the document service's test hooks on (docs.Deps.TestHooks), whatever
// DISPATCH_TEST_HOOKS says: dispatchd-test serves every hook. documentDeps calls it. The
// production build's twin does nothing.
func documentTestHooks(built *docs.Deps) {
	built.TestHooks = docs.TestHooks{Enabled: true}
}
