package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchBootConfig struct {
	SearchHedgeAfter         time.Duration
	MeaningVectorArms        bool
	MeaningSlots             int
	SearchAddedIssues        bool
	FileSearch               store.FileSearch
	SearchItemsWriters       int
	SearchOneKeywordList     bool
	SearchOneListRestricted  bool
	SearchConditionStops     bool
	SearchCountedBatch       bool
	SearchListedTitles       bool
	SearchIndexJoinsInSteps  bool
	SearchPagesWarmBytes     int64
	MeaningVectorsFillPacing api.FillPacing
	MeaningGraphBuild        store.GraphBuildBudget
	MeaningVectorPrewarm     core.MeaningVectorPrewarm
	SearchCoverageWindow     embedqueue.CoverageWindow
}

func collectBootSearchHedge(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchHedgeAfter, err = searchHedgeAfter(env)
	problems.invalid("DISPATCH_SEARCH_HEDGE_AFTER", err)
	return boot
}

func collectBootSearchMeaning(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.MeaningVectorArms, err = meaningVectorArms(env)
	problems.invalid("DISPATCH_MEANING_VECTOR_ARMS", err)
	if boot.MeaningVectorArms && boot.SearchHedgeAfter > 0 {
		problems.group("conflict", errHedgeBesideTheArms, "DISPATCH_SEARCH_HEDGE_AFTER", "DISPATCH_MEANING_VECTOR_ARMS")
	}
	slots, _, err := integerSetting(env, meaningSlotsSetting)
	problems.invalid(meaningSlotsSetting, err)
	boot.MeaningSlots = int(slots)
	checkMeaningSlotConnections(boot, problems)
	return boot
}

func collectBootSearchCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchAddedIssues, err = settingOn(env, "DISPATCH_SEARCH_ADDED_ISSUES")
	problems.invalid("DISPATCH_SEARCH_ADDED_ISSUES", err)
	boot.FileSearch, err = fileSearch(env)
	problems.invalid("DISPATCH_FILE_SEARCH", err)
	writers, _, err := integerSetting(env, searchItemsWritersSetting)
	problems.invalid(searchItemsWritersSetting, err)
	boot.SearchItemsWriters = int(writers)
	checkSearchItemsWriterConnections(boot, problems)
	boot.SearchOneKeywordList, err = searchOneKeywordList(env, searchKeywordListSetting)
	problems.invalid(searchKeywordListSetting, err)
	boot.SearchOneListRestricted, err = searchOneKeywordList(env, searchKeywordListRestrictedSetting)
	problems.invalid(searchKeywordListRestrictedSetting, err)
	boot.SearchIndexJoinsInSteps, err = searchIndexJoinsInSteps(env)
	problems.invalid(searchIndexJoinsSetting, err)
	boot.SearchPagesWarmBytes, _, err = integerSetting(env, searchPagesWarmBytesSetting)
	problems.invalid(searchPagesWarmBytesSetting, err)
	conditionStopOff, err := fillOff(env, searchConditionStopSetting)
	boot.SearchConditionStops = !conditionStopOff
	problems.invalid(searchConditionStopSetting, err)
	boot.SearchCountedBatch, err = searchCountedBatch(env)
	problems.invalid(searchKeywordBatchSetting, err)
	boot.SearchListedTitles, err = searchListedTitles(env)
	problems.invalid(searchKeywordTitlesSetting, err)
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
	boot.MeaningGraphBuild = meaningGraphBuildBudget(env, problems)
	boot.MeaningVectorPrewarm = meaningVectorPrewarm(env, problems)
	boot.SearchCoverageWindow = searchCoverageWindow(env, problems)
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

func meaningVectorsFillPacing(env settingValues, problems *settingProblems) api.FillPacing {
	pacing := api.DefaultMeaningVectorsPacing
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

func meaningGraphBuildBudget(env settingValues, problems *settingProblems) store.GraphBuildBudget {
	budget := store.GraphBuildBudget{MemoryBytes: store.DefaultGraphBuildMemory, CPUs: 1}
	workers, _, err := integerSetting(env, "DISPATCH_MEANING_GRAPH_BUILD_WORKERS")
	problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_WORKERS", err)
	budget.Workers = int(workers)
	cpus, set, err := integerSetting(env, "DISPATCH_MEANING_GRAPH_BUILD_CPUS")
	problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", err)
	switch {
	case err != nil:
		budget.CPUs = 1 + budget.Workers
	case set:
		budget.CPUs = int(cpus)
	}
	if budget.CPUs < 1+budget.Workers {
		problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_CPUS=%d is under 1 + DISPATCH_MEANING_GRAPH_BUILD_WORKERS=%d: each build counts one CPU and one for each worker", budget.CPUs, budget.Workers))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_GRAPH_BUILD_MEMORY")); raw != "" {
		memory, err := parseGraphBuildMemory(raw)
		switch {
		case err != nil:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY: %w", err))
		case memory < store.MinGraphBuildMemory:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q (expected at least 64MB, the least a graph build gets)", raw))
		default:
			if err := validateGraphBuildMemory(memory, budget.Workers); err != nil {
				problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q: %w", raw, err))
			} else {
				budget.MemoryBytes = memory
			}
		}
	}
	return budget
}

const maxGraphBuildWorkers = 8

const graphBuildMemoryCeiling int64 = 44 << 30

const maxMaintenanceWorkMemKB = 2147483647

var graphBuildMemoryPattern = regexp.MustCompile(`^([0-9]+)(kB|MB|GB|TB)$`)

var graphBuildMemoryUnitsKB = map[string]int64{"kB": 1, "MB": 1 << 10, "GB": 1 << 20, "TB": 1 << 30}

func parseGraphBuildMemory(raw string) (int64, error) {
	parts := graphBuildMemoryPattern.FindStringSubmatch(raw)
	if parts == nil {
		return 0, fmt.Errorf("the build memory %q is no PostgreSQL size: write a whole number and kB, MB, GB or TB, such as 44GB", raw)
	}
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || number > maxMaintenanceWorkMemKB/graphBuildMemoryUnitsKB[parts[2]] {
		return 0, fmt.Errorf("the build memory %q is more than PostgreSQL's largest maintenance_work_mem, %dkB", raw, int64(maxMaintenanceWorkMemKB))
	}
	return number * graphBuildMemoryUnitsKB[parts[2]] << 10, nil
}

func validateGraphBuildMemory(bytes int64, workers int) error {
	switch {
	case bytes <= 0:
		return fmt.Errorf("the build memory is %d bytes; it must be positive", bytes)
	case bytes > maxMaintenanceWorkMemKB<<10:
		return fmt.Errorf("the build memory is %d bytes, more than PostgreSQL's largest maintenance_work_mem, %dkB", bytes, int64(maxMaintenanceWorkMemKB))
	case workers > 0 && bytes > graphBuildMemoryCeiling:
		return fmt.Errorf("the build memory is %d bytes, more than 44 GiB, with %d build workers: on the production tier a "+
			"parallel HNSW build's shared-memory segment of 47 GiB was allocated at 2 and 4 workers and one of 47.25 GiB "+
			"was refused with SQLSTATE 53100, and 44 GiB keeps about 3 GiB for the instance's other shared-memory users", bytes, workers)
	}
	return nil
}
