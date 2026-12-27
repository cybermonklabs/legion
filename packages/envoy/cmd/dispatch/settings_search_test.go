package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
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
	"DISPATCH_MEANING_VECTOR_ARMS": func(t *testing.T) {
		// on hands the router the meaning vector residency it was handed, the one configureRuntime
		// made, so the prewarm and the search share it; unset or off hands it none, whatever it was
		// handed (a server with no arm, api.Deps.MeaningVectors). appContextOptions makes none of its
		// own. Any other value refuses the boot, naming the variable and the value.
		for value, on := range map[string]bool{"": false, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": value})
			if boot.MeaningVectorArms != on {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: MeaningVectorArms = %v, want %v", value, boot.MeaningVectorArms, on)
			}
			handed := api.NewMeaningVectorResidency()
			if options := appContextOptions(boot, routes.AppContextOptions{MeaningVectors: handed}); (options.MeaningVectors == handed) != on || (options.MeaningVectors == nil) == on {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: the router is handed the residency %t, any residency %t; want %t and %t",
					value, options.MeaningVectors == handed, options.MeaningVectors != nil, on, on)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.MeaningVectors != nil {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q with no residency made: the router is handed one, want none: configureRuntime makes it", value)
			}
		}
		for _, value := range []string{"ON", "On", " on", "1", "true", "yes", "enabled"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": value}, `DISPATCH_MEANING_VECTOR_ARMS="`+value+`" (expected on or off)`)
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

// The boot refuses DISPATCH_SEARCH_HEDGE_AFTER beside DISPATCH_MEANING_VECTOR_ARMS=on, naming both
// (errHedgeBesideTheArms): with the arms on, a search already runs its keyword read beside its
// vector arms on a second connection, and the hedge's keyword read would take a third. The controls
// are each setting alone, and the hedge beside the arms off, each of which boots.
func TestTheBootRefusesTheHedgeBesideTheVectorArms(t *testing.T) {
	t.Parallel()
	refusedWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": "9s", "DISPATCH_MEANING_VECTOR_ARMS": "on"},
		"DISPATCH_SEARCH_HEDGE_AFTER and DISPATCH_MEANING_VECTOR_ARMS=on are both set")
	for _, overrides := range []map[string]string{
		{"DISPATCH_SEARCH_HEDGE_AFTER": "9s"},
		{"DISPATCH_MEANING_VECTOR_ARMS": "on"},
		{"DISPATCH_SEARCH_HEDGE_AFTER": "9s", "DISPATCH_MEANING_VECTOR_ARMS": "off"},
	} {
		if _, err := resolveBootConfig(bootEnvironment(overrides)); err != nil {
			t.Errorf("control: resolveBootConfig(%v) refused the boot: %v, want it to boot", overrides, err)
		}
	}
}
