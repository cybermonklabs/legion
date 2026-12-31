package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_SEARCH_HEDGE_AFTER": func(t *testing.T) {
		for value, want := range map[string]time.Duration{"": 0, " ": 0, "9s": 9 * time.Second, " 9s ": 9 * time.Second, "14.999s": 14999 * time.Millisecond, "1ms": time.Millisecond} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value})
			if boot.SearchHedgeAfter != want {
				t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: SearchHedgeAfter = %s, want %s", value, boot.SearchHedgeAfter, want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchHedgeAfter != want {
				t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: the router is handed SearchHedgeAfter = %s, want %s", value, options.SearchHedgeAfter, want)
			}
		}
		for _, value := range []string{"0", "0s", "-9s", "15s", "1m", "9", "nine seconds"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value},
				`DISPATCH_SEARCH_HEDGE_AFTER="`+value+`" (expected a positive Go duration below 15s`)
		}
	},
	"DISPATCH_FILE_SEARCH": func(t *testing.T) {
		for value, want := range map[string]store.FileSearch{"": store.FileSearchOff, "off": store.FileSearchOff, "uploads": store.FileSearchUploads, "all": store.FileSearchAll} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_FILE_SEARCH": value}); boot.FileSearch != want {
				t.Errorf("DISPATCH_FILE_SEARCH=%q: FileSearch = %d, want %d", value, boot.FileSearch, want)
			}
		}
		for _, value := range []string{"ALL", " all", "on", "1", "files"} {
			refusedWith(t, map[string]string{"DISPATCH_FILE_SEARCH": value}, `DISPATCH_FILE_SEARCH="`+value+`" (expected off, uploads or all)`)
		}
	},
	"DISPATCH_SEARCH_ADDED_ISSUES": func(t *testing.T) {
		for value, on := range map[string]bool{"": false, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_ADDED_ISSUES": value})
			if boot.SearchAddedIssues != on {
				t.Errorf("DISPATCH_SEARCH_ADDED_ISSUES=%q: SearchAddedIssues = %v, want %v", value, boot.SearchAddedIssues, on)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchAddedIssues != on {
				t.Errorf("DISPATCH_SEARCH_ADDED_ISSUES=%q: the router is handed SearchAddedIssues = %v, want %v", value, options.SearchAddedIssues, on)
			}
		}
		for _, value := range []string{"ON", "On", " on", "1", "true", "yes"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_ADDED_ISSUES": value}, `DISPATCH_SEARCH_ADDED_ISSUES="`+value+`" (expected on or off)`)
		}
	},
})
