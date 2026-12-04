//go:build !testhooks

package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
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

// testResetters is empty: the production build has no test reset hook, so no registry of the
// components it resets.
type testResetters struct{}

// newTestResetters answers nil: the production build makes no registry.
func newTestResetters() *testResetters { return nil }

// appTestResetters does nothing: the production build's API carries no registry.
func appTestResetters(*routes.AppContextOptions, *testResetters) {}

// registerTestResetter does nothing: the production build registers no component, and its
// components have no ResetForTest.
func registerTestResetter(*testResetters, string, any) {}

// registerEmbedderPace does nothing: the production build registers no pace.
func registerEmbedderPace(*testResetters, embedqueue.Deps) {}
