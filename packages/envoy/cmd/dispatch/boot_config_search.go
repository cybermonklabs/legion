package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchBootConfig struct {
	SearchHedgeAfter         time.Duration
	SearchAddedIssues        bool
	FileSearch               store.FileSearch
	MeaningVectorsFillPacing search.FillPacing
	SearchCoverageWindow     embedqueue.CoverageWindow
	Reranker                 core.SearchReranking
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
	boot.FileSearch, err = fileSearch(env)
	problems.invalid("DISPATCH_FILE_SEARCH", err)
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
	boot.SearchCoverageWindow = searchCoverageWindow(env, problems)
	return boot
}

func collectBootSearchReranker(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Reranker = collectReranker(env, problems)
	return boot
}

func searchHedgeAfter(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_HEDGE_AFTER"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 || value >= core.SearchStatementBound {
		return 0, fmt.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q (expected a positive Go duration below %s, the bound on a search statement, such as 9s; leave it unset for no hedge)", raw, core.SearchStatementBound)
	}
	return value, nil
}

func fileSearch(env settingValues) (store.FileSearch, error) {
	switch value := env.get("DISPATCH_FILE_SEARCH"); value {
	case "", "off":
		return store.FileSearchOff, nil
	case "uploads":
		return store.FileSearchUploads, nil
	case "all":
		return store.FileSearchAll, nil
	default:
		return store.FileSearchOff, fmt.Errorf("DISPATCH_FILE_SEARCH=%q (expected off, uploads or all)", value)
	}
}

func meaningVectorsFillPacing(env settingValues, problems *settingProblems) search.FillPacing {
	pacing := search.DefaultMeaningVectorsPacing
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_DUTY")); raw != "" {
		duty, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(duty >= api.FillMinDuty && duty <= 1) {
			problems.invalid("DISPATCH_MEANING_FILL_DUTY", fmt.Errorf("DISPATCH_MEANING_FILL_DUTY=%q (expected a number from 0.001 to 1, such as 0.25)", raw))
		} else {
			pacing.Duty = duty
		}
	}
	rate, set, err := integerSetting(env, "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND")
	problems.invalid("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", err)
	if set {
		pacing.WALBytesPerSecond = rate
	}
	return pacing
}
