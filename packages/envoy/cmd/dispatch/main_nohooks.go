//go:build !testhooks

package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func testHookAgentStream() agentstream.Source { return nil }

func applyStagedSetting(bootConfig) {}

func applyCoverageSettings(bootConfig) {}

func applyMigrateRetryBudget(*store.Store, bootConfig) {}
