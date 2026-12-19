package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
)

// embedqueueBootConfig holds the embedqueue module's part of bootConfig.
type embedqueueBootConfig struct {
	// CoverageFillTimeout bounds the whole fill of the search coverage counts in place of
	// embedqueue's own, zero for that; only DISPATCH_TEST_COVERAGE_FILL_TIMEOUT, under the test
	// hooks, sets it, so a test sees a fill reach its timeout without waiting a deployment's out.
	CoverageFillTimeout time.Duration
	// CoverageFillBackoff replaces embedqueue's initial 10 s retry bound so a test can see a
	// failed fill retried promptly. Zero keeps the default. Only DISPATCH_TEST_COVERAGE_FILL_BACKOFF,
	// under the test hooks, sets it.
	CoverageFillBackoff time.Duration
	// CoverageStatementTimeout bounds the search coverage route's statement in place of
	// embedqueue's 10 s, zero for that; only DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT, under the
	// test hooks, sets it, so a test sees the route's 503 SEARCH_COVERAGE_TIMEOUT at once.
	CoverageStatementTimeout time.Duration
	// CoverageFillFailures is how many fills of the search coverage counts fail before their first
	// statement, zero for none; only DISPATCH_TEST_COVERAGE_FILL_FAILURES, under the test hooks,
	// sets it, so a test sees a failed fill logged and tried again.
	CoverageFillFailures int
	// EmbedderOff builds no embedder, whatever DISPATCH_EMBEDDER and the AWS SDK's own variables
	// would have built: meaning search answers keyword-only and the embedding queue does nothing.
	// Only DISPATCH_TEST_EMBEDDER_OFF=1, under the test hooks, sets it.
	EmbedderOff bool
	// Embedder is where meaning search embeds text (DISPATCH_EMBEDDER and DISPATCH_AZURE_*),
	// checked whole; newEmbedder builds its client.
	Embedder embedderConfig
}

func resolveBootEmbedqueueTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.CoverageFillBackoff > embedqueue.CoverageFirstBackoff {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_COVERAGE_FILL_BACKOFF=%q (expected at most %s, a deployment's first retry bound: a test shortens the wait after a failed fill, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_COVERAGE_FILL_BACKOFF")), embedqueue.CoverageFirstBackoff)
	}
	if err := testHookCount(env, "DISPATCH_TEST_COVERAGE_FILL_FAILURES", boot.TestHooksEnabled, &boot.CoverageFillFailures); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootEmbedqueueFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	boot.Embedder, err = resolveEmbedder(env)
	if err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootEmbedqueueDevEmbedder(boot bootConfig, devSignIn bool) (bootConfig, error) {
	// The dev embedder's vectors mean nothing beyond the words a text and a query share, so a
	// deployment that set it would answer meaning search with them and never know.
	if !devSignIn && boot.Embedder.Place == embed.PlaceDev {
		return bootConfig{}, errors.New("DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1, by the processes of one local harness; unset it, and set DISPATCH_EMBEDDER to embed a deployment's text at a model service")
	}
	return boot, nil
}
