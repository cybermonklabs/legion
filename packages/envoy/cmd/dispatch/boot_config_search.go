package main

import (
	"fmt"
	"strconv"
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

func searchHedgeAfter(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_HEDGE_AFTER"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 || value >= api.SearchStatementBound {
		return 0, fmt.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q (expected a positive Go duration below %s, the bound on a search statement, such as 9s; leave it unset for no hedge)", raw, api.SearchStatementBound)
	}
	return value, nil
}

func meaningVectorsFillPacing(env settingValues, problems *settingProblems) api.MeaningVectorsPacing {
	pacing := api.DefaultMeaningVectorsPacing
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_DUTY")); raw != "" {
		duty, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(duty >= api.MeaningVectorsMinDuty && duty <= 1) {
			problems.invalid("DISPATCH_MEANING_FILL_DUTY", fmt.Errorf("DISPATCH_MEANING_FILL_DUTY=%q (expected a number from 0.001 to 1, such as 0.25)", raw))
		} else {
			pacing.Duty = duty
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND")); raw != "" {
		rate, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || rate <= 0 {
			problems.invalid("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", fmt.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q (expected a positive whole number of bytes, such as 2097152)", raw))
		} else {
			pacing.WALBytesPerSecond = rate
		}
	}
	return pacing
}
