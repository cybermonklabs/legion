//go:build testhooks

package main

import (
	"log/slog"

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
// It keeps the registry of the components the reset hook resets, which main handed the options
// before (appTestResetters). appContextOptions calls it. The production build's twin does nothing.
func appTestHooks(built *routes.AppContextOptions) {
	if testHooksOff {
		return
	}
	built.TestHooks.Enabled = true
}

// testResetters is the registry of the components the API's test reset hook resets
// (api.TestHooks.Resetters). The production build's is an empty type of its own, which main never
// makes.
type testResetters = api.TestResetters

// newTestResetters makes the registry main fills with each component that holds state in memory
// a reset of the database leaves wrong (registerTestResetter). main makes it before the first such
// component and before the API's deps, which carry it (appTestResetters), registers each component
// beside its construction, and registers every one before the listener serves. It is nil under
// testHooksOff, which mounts no reset hook. The production build's twin answers nil.
func newTestResetters() *testResetters {
	if testHooksOff {
		return nil
	}
	return &api.TestResetters{}
}

// appTestResetters hands resetters to the API's deps (api.TestHooks.Resetters, through
// routes.AppContextOptions); main fills it afterwards. The production build's twin does nothing.
func appTestResetters(built *routes.AppContextOptions, resetters *testResetters) {
	built.TestHooks.Resetters = resetters
}

// registerTestResetter registers component in resetters under name, the name the test reset
// hook reports it by; a nil registry (testHooksOff) registers nothing. The production build's
// twin does nothing.
func registerTestResetter(resetters *testResetters, name string, component api.TestResetter) {
	if resetters == nil {
		return
	}
	resetters.Register(name, component)
}

// registerEmbedderPace registers the pace of the embedding queue (embedqueue.Deps.Paced) under
// embedder_rate, so a throttle one test met does not pace the next (embed.RateLimitedEmbedder's
// ResetForTest); a queue with no embedder has no pace and registers nothing. The production
// build's twin does nothing.
func registerEmbedderPace(resetters *testResetters, queue embedqueue.Deps) {
	if pace := queue.PaceForTest(); pace != nil {
		registerTestResetter(resetters, "embedder_rate", pace)
	}
}
