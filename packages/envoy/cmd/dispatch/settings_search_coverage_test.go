package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE": func(t *testing.T) {
		for value, want := range map[string]int64{"": 1782, " ": 1782, "1": 1, " 1000 ": 1000, "2147483647": 2147483647, "9223372036854775807": 9223372036854775807} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE": value})
			if want := (embedqueue.CoverageWindow{RateItemsPerMinute: want, FloorSeconds: 43200}); boot.SearchCoverageWindow != want {
				t.Errorf("DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE=%q: got %+v, want %+v", value, boot.SearchCoverageWindow, want)
			}
		}
		for _, value := range []string{"0", "-1", "+1", "+5", "1x", "1.5", "1,782", "9223372036854775808"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE": value},
				`DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE="`+value+`" (expected a positive integer)`)
		}
	},
	"DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR": func(t *testing.T) {
		for value, want := range map[string]int64{"": 43200, " ": 43200, "1s": 1, " 90m ": 5400, "100s": 100} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR": value})
			if want := (embedqueue.CoverageWindow{RateItemsPerMinute: 1782, FloorSeconds: want}); boot.SearchCoverageWindow != want {
				t.Errorf("DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR=%q: got %+v, want %+v", value, boot.SearchCoverageWindow, want)
			}
		}
		for _, value := range []string{"0s", "-12h", "43200", "1500ms", "half a day"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR": value},
				`DISPATCH_SEARCH_COVERAGE_WINDOW_FLOOR="`+value+`" (expected a positive Go duration of whole seconds`)
		}
	},
})
