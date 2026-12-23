//go:build testhooks

package main

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// testHooksOff turns off the test hooks' switches in this process while keeping the
// DISPATCH_TEST_* settings taken: the memory suite (memory_harness_test.go) sets it before main
// runs so the measured server matches production's hook switches. dispatchd-test never sets it, so
// every switch stays on there.
var testHooksOff bool

// testHookAgentStream is the in-process agent conversation source a test hook publishes into, for
// dispatchd-test with no NATS: the e2e harness has no session and no bus to take frames from. The
// production build's twin answers nil.
func testHookAgentStream() agentstream.Source {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: agent conversation relay served from the test hook")
	return agentstream.NewMemory()
}

// testHookAgentPublisher is the recorder a targeted message for a session no store holds is queued
// in, for dispatchd-test with no NATS: the e2e harness reads it through GET
// /api/v1/messages/_test/queued. The production build's twin answers nil.
func testHookAgentPublisher() api.AgentPublisher {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: targeted messages for a session no store holds go to the test hook's recorder")
	return api.NewAgentPublishRecorder()
}

// createStagedLine is the line a test process logs at boot when DISPATCH_TEST_CREATE_STAGED=1
// makes every element its block schema stages for the next version creatable
// (pmdoc.CreateStagedForTest).
const createStagedLine = "dispatch: this test process creates the elements its block schema stages for the next version"

// applyStagedSetting makes a process told to (DISPATCH_TEST_CREATE_STAGED) create the elements its
// manifest stages for the next version. main calls it before the first install of the manifest.
// The production build's twin does nothing.
func applyStagedSetting(boot bootConfig) {
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn(createStagedLine, "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
}

// applyCoverageSettings applies the DISPATCH_TEST_COVERAGE_* settings: they shorten the coverage
// counts fill's timeout, its first retry bound and the coverage route's bound and make fills fail.
// main calls it before the counts loop starts. The production build's twin does nothing.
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

// documentTestHooks turns the document service's test hooks on (docs.Deps.TestHooks): dispatchd-test
// serves every hook, with no setting to turn them on. documentDeps calls it. The production build's
// twin does nothing.
func documentTestHooks(built *docs.Deps) {
	if testHooksOff {
		return
	}
	built.TestHooks = docs.TestHooks{Enabled: true}
}

// appTestHooks turns the API's test hooks on (api.Deps.TestHooks, through
// routes.AppContextOptions): dispatchd-test serves every hook, with no setting to turn them on.
// appContextOptions calls it, and keeps the test models testHookModels set. The production
// build's twin does nothing.
func appTestHooks(built *routes.AppContextOptions) {
	if testHooksOff {
		return
	}
	built.TestHooks.Enabled = true
}

// recordRequestStarts stamps each request at the server's root handler
// (accesslog.RecordRequestStart), so a route's access line and its refusal read the moment the
// server took the request, which the test hooks' traces compare. The production build's twin
// answers handler as it is.
func recordRequestStarts(handler http.Handler) http.Handler {
	if testHooksOff {
		return handler
	}
	return accesslog.RecordRequestStart(handler)
}

// repairTestHooks turns the API's test hooks on in the dependencies migrate's parent status repair
// writes with (api.Deps.TestHooks), as appTestHooks turns them on for the serving API, so a
// reopen the repair writes meets the hooks a serving process's would. The production build's twin
// does nothing.
func repairTestHooks(deps *api.Deps) {
	if testHooksOff {
		return
	}
	deps.TestHooks.Enabled = true
}
