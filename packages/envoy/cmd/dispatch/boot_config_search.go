package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type searchBootConfig struct {
	SearchIndexBackground    bool
	SearchIndexRetry         time.Duration
	SuggestionOutcomePeriod  time.Duration
	SearchHedgeAfter         time.Duration
	SearchAddedIssues        bool
	MeaningVectorsFillPacing api.MeaningVectorsPacing
}

func collectBootSearchHedge(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchHedgeAfter, err = searchHedgeAfter(env)
	problems.invalid("DISPATCH_SEARCH_HEDGE_AFTER", err)
	return boot
}

func collectBootSearchCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchAddedIssues, err = settingOn(env, "DISPATCH_SEARCH_ADDED_ISSUES")
	problems.invalid("DISPATCH_SEARCH_ADDED_ISSUES", err)
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
	return boot
}

func collectBootSearchSuggestionOutcomePeriod(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", testHookDuration(env, "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", boot.TestHooksEnabled, &boot.SuggestionOutcomePeriod))
	return boot
}

func collectBootSearchIndexRetry(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_SEARCH_INDEX_RETRY", testHookDuration(env, "DISPATCH_TEST_SEARCH_INDEX_RETRY", boot.TestHooksEnabled, &boot.SearchIndexRetry))
	return boot
}

func collectBootSearchTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.SearchIndexRetry > api.SearchIndexBuildRetry {
		problems.invalid("DISPATCH_TEST_SEARCH_INDEX_RETRY", fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_INDEX_RETRY")), api.SearchIndexBuildRetry))
	}
	problems.invalid("DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", testHookBool(env, "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", boot.TestHooksEnabled, &boot.SearchIndexBackground))
	return boot
}

func fillSearchDepsInput(boot bootConfig, input *api.SearchDepsInput) {
	input.SearchHedgeAfter = boot.SearchHedgeAfter
	input.SearchAddedIssues = boot.SearchAddedIssues
	input.SearchItemsWorkerRuns = true
}
