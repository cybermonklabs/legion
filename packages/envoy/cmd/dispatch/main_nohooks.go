//go:build !testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/agentstream"

func testHookAgentStream() agentstream.Source { return nil }

func applyStagedSetting(bootConfig) {}

func applyCoverageSettings(bootConfig) {}
