package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// searchBootConfig holds the search module's part of bootConfig.
type searchBootConfig struct {
	// SearchIndexBackground has the boot read search_items as larger than searchIndexSyncLimit,
	// whatever its size, so it leaves the search indexes to the background task
	// (buildSearchIndexesAtBoot). Only DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1, under the test
	// hooks, sets it, since no test can afford a table of that size.
	SearchIndexBackground bool
	// SearchIndexRetry replaces the background build's interval between tries
	// (api.SearchIndexBuildRetry, a minute), zero for that. Only DISPATCH_TEST_SEARCH_INDEX_RETRY,
	// under the test hooks, sets it, so a test whose held key keeps the build waiting sees it try
	// again soon after the key is free; resolveBootConfig refuses one longer than a minute.
	SearchIndexRetry time.Duration
	// SearchHedgeAfter is DISPATCH_SEARCH_HEDGE_AFTER (searchHedgeAfter): how long a search of the
	// present lets its meaning statement run before it starts its keyword statement beside it
	// (api.Deps.SearchHedgeAfter). Zero, unset, is no hedge.
	SearchHedgeAfter time.Duration
	// MeaningVectorsFillPacing holds DISPATCH_MEANING_FILL_DUTY and
	// DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND for the background meaning vector fill.
	MeaningVectorsFillPacing api.MeaningVectorsPacing
}

func resolveBootSearchCore(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.SearchHedgeAfter, err = searchHedgeAfter(env); err != nil {
		return bootConfig{}, err
	}
	if boot.MeaningVectorsFillPacing, err = meaningVectorsFillPacing(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootSearchTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.SearchIndexRetry > api.SearchIndexBuildRetry {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_INDEX_RETRY")), api.SearchIndexBuildRetry)
	}
	if err := testHookBool(env, "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", boot.TestHooksEnabled, &boot.SearchIndexBackground); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func fillSearchDepsInput(boot bootConfig, input *api.SearchDepsInput) {
	input.SearchHedgeAfter = boot.SearchHedgeAfter
	// main starts the search items worker (startStoreLoops, api.RunSearchItemsWorker) before it
	// serves, in every process, so no search drains the queue itself (api.Deps.SearchItemsWorkerRuns).
	input.SearchItemsWorkerRuns = true
}
