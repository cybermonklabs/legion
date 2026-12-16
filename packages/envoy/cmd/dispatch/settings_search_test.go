package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_SEARCH_FILL": func(t *testing.T) {
		for value, off := range map[string]bool{"": false, "on": false, "off": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}); boot.SearchFillOff != off {
				t.Errorf("DISPATCH_SEARCH_FILL=%q: SearchFillOff = %v, want %v", value, boot.SearchFillOff, off)
			}
		}
		for _, value := range []string{"OFF", "Off", " off", "0", "false", "no", "yes", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}, `DISPATCH_SEARCH_FILL="`+value+`" (expected on or off)`)
		}
	},
	"DISPATCH_SEARCH_HEDGE_AFTER": func(t *testing.T) {
		// A positive Go duration below the bound on a search's statements, whitespace at either
		// end ignored, handed to the router, which passes it to the API's dependencies
		// (routes.BuildAppContext). Unset or empty, it is 0, no hedge. Any other value refuses
		// the boot, naming the variable and the value.
		for value, want := range map[string]time.Duration{"": 0, " ": 0, "3s": 3 * time.Second, " 3s ": 3 * time.Second, "4.499s": 4499 * time.Millisecond, "1ms": time.Millisecond} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value})
			if boot.SearchHedgeAfter != want {
				t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: SearchHedgeAfter = %s, want %s", value, boot.SearchHedgeAfter, want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchHedgeAfter != want {
				t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: the router is handed SearchHedgeAfter = %s, want %s", value, options.SearchHedgeAfter, want)
			}
		}
		for _, value := range []string{"0", "0s", "-3s", "4.5s", "9s", "1m", "3", "three seconds"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value},
				`DISPATCH_SEARCH_HEDGE_AFTER="`+value+`" (expected a positive Go duration below 4.5s`)
		}
	},
})
