//go:build !testhooks

package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// testHookAgentStream answers nil: the production build has no in-process agent conversation
// source, so with no NATS the relay is off.
func testHookAgentStream() agentstream.Source { return nil }

// applyStagedSetting does nothing: the production build creates no element its manifest stages.
func applyStagedSetting(bootConfig) {}

// applyCoverageSettings does nothing: the production build applies no coverage test setting.
func applyCoverageSettings(bootConfig) {}

// documentTestHooks does nothing: the production build's document service has no test hooks to
// turn on (docs.Deps.TestHooks is empty).
func documentTestHooks(*docs.Deps) {}
