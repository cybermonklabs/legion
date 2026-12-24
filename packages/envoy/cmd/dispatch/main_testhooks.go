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

var testHooksOff bool

func testHookAgentStream() agentstream.Source {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: agent conversation relay served from the test hook")
	return agentstream.NewMemory()
}

func testHookAgentPublisher() api.AgentPublisher {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: targeted messages for a session no store holds go to the test hook's recorder")
	return api.NewAgentPublishRecorder()
}

const createStagedLine = "dispatch: this test process creates the elements its block schema stages for the next version"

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

func documentTestHooks(built *docs.Deps) {
	if testHooksOff {
		return
	}
	built.TestHooks = docs.TestHooks{Enabled: true}
}

func appTestHooks(built *routes.AppContextOptions) {
	if testHooksOff {
		return
	}
	built.TestHooks.Enabled = true
}

func recordRequestStarts(handler http.Handler) http.Handler {
	if testHooksOff {
		return handler
	}
	return accesslog.RecordRequestStart(handler)
}

func repairTestHooks(deps *api.Deps) {
	if testHooksOff {
		return
	}
	deps.TestHooks.Enabled = true
}
