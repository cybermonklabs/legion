package main

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/logtest"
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
	"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": func(t *testing.T) {
		const name = "DISPATCH_TEXT_FILL_PAUSE_BACKENDS"
		for value, want := range map[string]int{"": textversions.DefaultPauseBackends, "1": 1, " 21 ": 21} {
			if got := resolveWith(t, map[string]string{name: value}).TextFillPauseBackends; got != want {
				t.Errorf("%s=%q: TextFillPauseBackends = %d, want %d", name, value, got, want)
			}
		}
		for _, value := range []string{"0", "-1", "2.5"} {
			refusedWith(t, map[string]string{name: value}, fmt.Sprintf("%s=%q (expected a positive integer)", name, value))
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
		for value, on := range map[string]bool{"": false, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": value})
			if boot.MeaningVectorArms != on {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: MeaningVectorArms = %v, want %v", value, boot.MeaningVectorArms, on)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.MeaningVectorArms != on {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: the router is handed MeaningVectorArms = %t, want %t", value, options.MeaningVectorArms, on)
			}
		}
		for _, value := range []string{"ON", "On", " on", "1", "true", "yes", "enabled"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": value}, `DISPATCH_MEANING_VECTOR_ARMS="`+value+`" (expected on or off)`)
		}
	},
	"DISPATCH_MEANING_SLOTS": func(t *testing.T) {
		for value, want := range map[string]int{"": 0, " ": 0, "2": 2, " 8 ": 8} {
			boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_SLOTS": value})
			if boot.MeaningSlots != want {
				t.Errorf("DISPATCH_MEANING_SLOTS=%q: MeaningSlots = %d, want %d", value, boot.MeaningSlots, want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.MeaningSlots != want {
				t.Errorf("DISPATCH_MEANING_SLOTS=%q: the router is handed MeaningSlots = %d, want %d", value, options.MeaningSlots, want)
			}
		}
		for _, value := range []string{"0", "1", "-4", "+4", "2.5", "four"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_SLOTS": value}, `DISPATCH_MEANING_SLOTS="`+value+`" (expected a whole number of at least 2`)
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
	"DISPATCH_SEARCH_KEYWORD_LIST": func(t *testing.T) {
		for value, kinds := range map[string]bool{"": false, "one": false, "kinds": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST": value})
			if boot.SearchKindLists != kinds {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST=%q: SearchKindLists = %v, want %v", value, boot.SearchKindLists, kinds)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchKindLists != kinds {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST=%q: the router is handed SearchKindLists = %v, want %v", value, options.SearchKindLists, kinds)
			}
		}
		for _, value := range []string{"One", "KINDS", " one", "on", "off", "2"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST": value}, `DISPATCH_SEARCH_KEYWORD_LIST="`+value+`" (expected one or kinds)`)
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

func TestTheBootHoldsTheMeaningSlotsToTheSharedPool(t *testing.T) {
	t.Parallel()
	const slots, pool, roles = "DISPATCH_MEANING_SLOTS", "DISPATCH_POOL_SIZE_SHARED", "DISPATCH_ROLES"
	fits := defaultSharedPoolSize / core.MeaningSlotConnections
	over := strconv.Itoa(fits + 1)
	enough := (fits + 1) * core.MeaningSlotConnections
	defaults := core.DefaultMeaningSlots * core.MeaningSlotConnections
	for _, row := range []struct {
		name            string
		env             map[string]string
		refused, warned bool
	}{
		{name: "nothing set"},
		{name: "the most slots the default pool serves", env: map[string]string{slots: strconv.Itoa(fits)}},
		{name: "one slot more", env: map[string]string{slots: over}, refused: true},
		{name: "one slot more in a pool of one connection too few", env: map[string]string{slots: over, pool: strconv.Itoa(enough - 1)}, refused: true},
		{name: "one slot more in a pool that serves it", env: map[string]string{slots: over, pool: strconv.Itoa(enough)}},
		{name: "one slot more in a process that searches nothing", env: map[string]string{slots: over, roles: "worker"}},
		{name: "the default slots in a pool that serves them", env: map[string]string{pool: strconv.Itoa(defaults)}},
		{name: "the default slots in a smaller pool", env: map[string]string{pool: strconv.Itoa(defaults - 1)}, warned: true},
		{name: "the default slots in a smaller pool of a process that searches nothing", env: map[string]string{pool: strconv.Itoa(defaults - 1), roles: "worker"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged := &logtest.Recorder{}
			problems := settingProblems{logger: slog.New(logged)}
			collectBootConfig(bootEnvironment(row.env), &problems)
			if refused := problems.has(slots); refused != row.refused {
				t.Errorf("%v: the boot refuses %s %t (%v), want %t", row.env, slots, refused, problems.first(), row.refused)
			}
			if warned := len(logged.Records()) == 1; warned != row.warned {
				t.Errorf("%v: the boot logged %d lines, want a warning %t", row.env, len(logged.Records()), row.warned)
			}
		})
	}
}

func TestTheBootWarnsOfASmallPoolForADeferredMigrationBesideTheGraphBuilds(t *testing.T) {
	t.Parallel()
	const pool, cpus, step, roles = "DISPATCH_POOL_SIZE_SHARED", "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "DISPATCH_MIGRATE_STEP", "DISPATCH_ROLES"
	for _, row := range []struct {
		name   string
		env    map[string]string
		warned bool
	}{
		{name: "nothing set"},
		{name: "a pool of one connection too few", env: map[string]string{roles: "worker", pool: "8"}, warned: true},
		{name: "every role in such a pool", env: map[string]string{pool: "8"}, warned: true},
		{name: "a pool that is large enough", env: map[string]string{roles: "worker", pool: "9"}},
		{name: "a second CPU for the builds", env: map[string]string{roles: "worker", pool: "12", cpus: "2"}, warned: true},
		{name: "a second CPU and four connections more", env: map[string]string{roles: "worker", pool: "13", cpus: "2"}},
		{name: "migrations as a step of their own", env: map[string]string{roles: "worker", pool: "8", step: "on"}},
		{name: "a process that builds nothing", env: map[string]string{roles: "api", pool: "8"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged := &logtest.Recorder{}
			problems := settingProblems{logger: slog.New(logged)}
			collectBootConfig(bootEnvironment(row.env), &problems)
			if first := problems.first(); first != nil {
				t.Fatalf("%v: the boot refuses the settings: %v", row.env, first)
			}
			warned := slices.ContainsFunc(logged.Records(), func(record slog.Record) bool { return record.Message == deferredMigrationSmallPoolLine })
			if warned != row.warned {
				t.Errorf("%v: the boot warns of a deferred migration in a small pool: %t, want %t", row.env, warned, row.warned)
			}
		})
	}
}
