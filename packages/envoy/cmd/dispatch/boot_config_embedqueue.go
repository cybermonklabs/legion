package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

type embedqueueBootConfig struct {
	CoverageFillTimeout      time.Duration
	CoverageFillBackoff      time.Duration
	CoverageStatementTimeout time.Duration
	CoverageFillFailures     int
	EmbedderOff              bool
	Embedder                 embedderConfig
}

func collectBootEmbedqueueCoverageDurations(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", boot.TestHooksEnabled, &boot.CoverageFillTimeout))
	problems.invalid("DISPATCH_TEST_COVERAGE_FILL_BACKOFF", testHookDuration(env, "DISPATCH_TEST_COVERAGE_FILL_BACKOFF", boot.TestHooksEnabled, &boot.CoverageFillBackoff))
	problems.invalid("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", testHookDuration(env, "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", boot.TestHooksEnabled, &boot.CoverageStatementTimeout))
	return boot
}

func collectBootEmbedqueueTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.CoverageFillBackoff > embedqueue.CoverageFirstBackoff {
		problems.invalid("DISPATCH_TEST_COVERAGE_FILL_BACKOFF", fmt.Errorf("DISPATCH_TEST_COVERAGE_FILL_BACKOFF=%q (expected at most %s, a deployment's first retry bound: a test shortens the wait after a failed fill, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_COVERAGE_FILL_BACKOFF")), embedqueue.CoverageFirstBackoff))
	}
	problems.invalid("DISPATCH_TEST_COVERAGE_FILL_FAILURES", testHookCount(env, "DISPATCH_TEST_COVERAGE_FILL_FAILURES", boot.TestHooksEnabled, &boot.CoverageFillFailures))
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
