//go:build !testhooks

package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// testHookAgentStream answers nil: the production build has no in-process agent conversation
// source, so with no NATS the relay is off.
func testHookAgentStream() agentstream.Source { return nil }

// testHookAgentPublisher answers nil: the production build has no in-process recorder to queue a
// targeted message in, so with no NATS such a message settles failed.
func testHookAgentPublisher() api.AgentPublisher { return nil }

// applyStagedSetting does nothing: the production build creates no element its manifest stages.
func applyStagedSetting(bootConfig) {}

// applyCoverageSettings does nothing: the production build applies no coverage test setting.
func applyCoverageSettings(bootConfig) {}

// documentTestHooks does nothing: the production build's document service has no test hooks to
// turn on (docs.Deps.TestHooks is empty).
func documentTestHooks(*docs.Deps) {}

// appTestHooks does nothing: the production build's API has no test hooks to turn on
// (api.Deps.TestHooks is empty).
func appTestHooks(*routes.AppContextOptions) {}

// testHookModels sets nothing: the production build has no test model a request may name, and
// refuses every request that names one (api's testModel).
func testHookModels(*routes.AppContextOptions, writingSettings, *modelpace.Pacer) error { return nil }

// recordRequestStarts answers handler as it is: the production build stamps no request at the
// server's root handler (accesslog.RecordRequestStart), which only dispatchd-test's hooks read.
func recordRequestStarts(handler http.Handler) http.Handler { return handler }

// repairTestHooks does nothing: the production build's API has no test hooks to turn on
// (api.Deps.TestHooks is empty).
func repairTestHooks(*api.Deps) {}
