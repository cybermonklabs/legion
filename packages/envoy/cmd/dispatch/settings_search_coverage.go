package main

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
)

var _ = declareSettingGroup(settingGroup{
	Order: 105,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE", Default: "`1782`", Required: "no",
			Integer: &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive integer"},
			Description: "How many items this deployment can embed in a minute, a positive whole number." +
				" Every 15 minutes one `worker` process writes the search coverage report to its log, with one line for each kind of item." +
				" The line has `\"over_window\":true` where an item of the kind has waited for its vector longer than the window." +
				" The window is one and a half times the time in which every item could be embedded again at this rate, and never less than `DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR`. Read at boot."},
		{Name: "DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR", Default: "`12h`", Required: "no",
			Description: "The shortest window of the search coverage report (`DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE`), a positive Go duration of whole seconds, such as `12h`. Read at boot."},
	},
})

func searchCoverageWindow(env settingValues, problems *settingProblems) embedqueue.CoverageWindow {
	window := embedqueue.DefaultCoverageWindow
	rate, _, err := integerSetting(env, "DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE")
	problems.invalid("DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE", err)
	window.RateItemsPerMinute = cmp.Or(rate, window.RateItemsPerMinute)
	if raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR")); raw != "" {
		floor, err := time.ParseDuration(raw)
		if err != nil || floor <= 0 || floor%time.Second != 0 {
			problems.invalid("DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR", fmt.Errorf("DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR=%q (expected a positive Go duration of whole seconds, such as 12h)", raw))
		} else {
			window.FloorSeconds = int64(floor / time.Second)
		}
	}
	return window
}
