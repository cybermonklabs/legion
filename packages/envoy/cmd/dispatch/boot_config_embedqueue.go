package main

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type embedqueueBootConfig struct {
	CoverageStatementTimeout time.Duration
	EmbedderOff              bool
	Embedder                 embedderConfig
}

func collectBootEmbedqueueCoverageDurations(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", boot.TestHooksEnabled, &boot.CoverageStatementTimeout))
	return boot
}

func collectBootEmbedqueueEmbedderOff(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_EMBEDDER_OFF", testHookBool(env, "DISPATCH_TEST_EMBEDDER_OFF", boot.TestHooksEnabled, &boot.EmbedderOff))
	return boot
}

func collectBootEmbedqueueFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Embedder = resolveEmbedder(env, problems)
	return boot
}

func collectBootEmbedqueueDevEmbedder(boot bootConfig, devSignIn bool, problems *settingProblems) bootConfig {
	// The dev embedder's vectors mean nothing beyond the words a text and a query share, so a
	// deployment that set it would answer meaning search with them and never know.
	if !devSignIn && boot.Embedder.Place == embed.PlaceDev && !problems.has("DISPATCH_DEV_SIGNIN") {
		problems.add("DISPATCH_DEV_EMBEDDER", "conflict", errors.New("DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_EMBEDDER to embed a deployment's text at a model service"))
	}
	return boot
}
