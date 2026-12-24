//go:build !testhooks

package main

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func testHookAgentStream() agentstream.Source { return nil }

func testHookAgentPublisher() api.AgentPublisher { return nil }

func applyStagedSetting(bootConfig) {}

func applyCoverageSettings(bootConfig) {}

func documentTestHooks(*docs.Deps) {}

func appTestHooks(*routes.AppContextOptions) {}

func testHookModels(*routes.AppContextOptions, writingSettings, *modelpace.Pacer) error { return nil }

func recordRequestStarts(handler http.Handler) http.Handler { return handler }

func repairTestHooks(*api.Deps) {}

func applyMigrateRetryBudget(*store.Store, bootConfig) {}

func beforeDeliveryCommit(string) func(context.Context, string, string) error { return nil }

func logDeferredIndexBuildDone() {}
