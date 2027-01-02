package main

import (
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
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
	"DISPATCH_MEANING_VECTOR_ARMS": func(t *testing.T) {
		for value, on := range map[string]bool{"": false, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_VECTOR_ARMS": value})
			if boot.MeaningVectorArms != on {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: MeaningVectorArms = %v, want %v", value, boot.MeaningVectorArms, on)
			}
			arms := core.MeaningVectorArmsOff
			if on {
				arms = core.MeaningVectorArmsOn
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.MeaningVectorArms != arms {
				t.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q: the router is handed MeaningVectorArms = %d, want %d", value, options.MeaningVectorArms, arms)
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
	"DISPATCH_SEARCH_KEYWORD_LIST": func(t *testing.T) {
		for value, one := range map[string]bool{"": false, "one": true, "kinds": false} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST": value})
			if boot.SearchOneKeywordList != one {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST=%q: SearchOneKeywordList = %v, want %v", value, boot.SearchOneKeywordList, one)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchOneKeywordList != one {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST=%q: the router is handed SearchOneKeywordList = %v, want %v", value, options.SearchOneKeywordList, one)
			}
		}
		for _, value := range []string{"One", "KINDS", " one", "on", "off", "2"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST": value}, `DISPATCH_SEARCH_KEYWORD_LIST="`+value+`" (expected one or kinds)`)
		}
	},
	"DISPATCH_SEARCH_CONDITION_STOP": func(t *testing.T) {
		for value, stops := range map[string]bool{"": true, "off": false, "on": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_CONDITION_STOP": value})
			if options := appContextOptions(boot, routes.AppContextOptions{}); boot.SearchConditionStops != stops || options.SearchConditionStops != stops {
				t.Errorf("DISPATCH_SEARCH_CONDITION_STOP=%q: SearchConditionStops = %v, and the router is handed %v, want %v", value, boot.SearchConditionStops, options.SearchConditionStops, stops)
			}
		}
	},
	"DISPATCH_SEARCH_KEYWORD_BATCH": func(t *testing.T) {
		for value, counted := range map[string]bool{"": false, "extension": false, "counted": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_BATCH": value})
			if options := appContextOptions(boot, routes.AppContextOptions{}); boot.SearchCountedBatch != counted || options.SearchCountedBatch != counted {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_BATCH=%q: SearchCountedBatch = %v, and the router is handed %v, want %v", value, boot.SearchCountedBatch, options.SearchCountedBatch, counted)
			}
		}
		for _, value := range []string{"Counted", " counted", "on", "off", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_BATCH": value}, `DISPATCH_SEARCH_KEYWORD_BATCH="`+value+`" (expected counted or extension)`)
		}
	},
	"DISPATCH_SEARCH_KEYWORD_TITLES": func(t *testing.T) {
		for value, listed := range map[string]bool{"": false, "ranked": false, "listed": true} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_TITLES": value})
			if options := appContextOptions(boot, routes.AppContextOptions{}); boot.SearchListedTitles != listed || options.SearchListedTitles != listed {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_TITLES=%q: SearchListedTitles = %v, and the router is handed %v, want %v", value, boot.SearchListedTitles, options.SearchListedTitles, listed)
			}
		}
		for _, value := range []string{"Listed", " listed", "on", "off", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_TITLES": value}, `DISPATCH_SEARCH_KEYWORD_TITLES="`+value+`" (expected listed or ranked)`)
		}
	},
	"DISPATCH_SEARCH_ITEMS_WRITERS": func(t *testing.T) {
		for value, want := range map[string]int{"": 0, "1": 1, "8": 8} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_ITEMS_WRITERS": value}); boot.SearchItemsWriters != want {
				t.Errorf("DISPATCH_SEARCH_ITEMS_WRITERS=%q: SearchItemsWriters = %d, want %d", value, boot.SearchItemsWriters, want)
			}
		}
		for _, value := range []string{"0", "9", "-1", "two"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_ITEMS_WRITERS": value}, `DISPATCH_SEARCH_ITEMS_WRITERS="`+value+`" (expected a whole number from 1 to 8)`)
		}
	},
	"DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED": func(t *testing.T) {
		for value, one := range map[string]bool{"": false, "one": true, "kinds": false} {
			boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED": value})
			if boot.SearchOneListRestricted != one {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=%q: SearchOneListRestricted = %v, want %v", value, boot.SearchOneListRestricted, one)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchOneListRestricted != one {
				t.Errorf("DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED=%q: the router is handed SearchOneListRestricted = %v, want %v", value, options.SearchOneListRestricted, one)
			}
		}
		for _, value := range []string{"One", "KINDS", " one", "on", "off", "2"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED": value}, `DISPATCH_SEARCH_KEYWORD_LIST_RESTRICTED="`+value+`" (expected one or kinds)`)
		}
	},
	"DISPATCH_SEARCH_PAGES_WARM_BYTES": func(t *testing.T) {
		for value, want := range map[string]int64{"": 0, " ": 0, "1": 1, " 107374182400 ": 107374182400} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_PAGES_WARM_BYTES": value}); boot.SearchPagesWarmBytes != want {
				t.Errorf("DISPATCH_SEARCH_PAGES_WARM_BYTES=%q: SearchPagesWarmBytes = %d, want %d", value, boot.SearchPagesWarmBytes, want)
			}
		}
		for _, value := range []string{"0", "-1", "1.5", "100GB"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_PAGES_WARM_BYTES": value},
				`DISPATCH_SEARCH_PAGES_WARM_BYTES="`+value+`" (expected a positive whole number of bytes, such as 107374182400)`)
		}
	},
	"DISPATCH_SEARCH_INDEX_JOINS": func(t *testing.T) {
		for value, steps := range map[string]bool{"": false, "writes": false, "steps": true} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_INDEX_JOINS": value}); boot.SearchIndexJoinsInSteps != steps {
				t.Errorf("DISPATCH_SEARCH_INDEX_JOINS=%q: SearchIndexJoinsInSteps = %v, want %v", value, boot.SearchIndexJoinsInSteps, steps)
			}
		}
		for _, value := range []string{"Steps", " steps", "on", "manual", "1"} {
			refusedWith(t, map[string]string{"DISPATCH_SEARCH_INDEX_JOINS": value}, `DISPATCH_SEARCH_INDEX_JOINS="`+value+`" (expected writes or steps)`)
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

func TestTheBootHoldsTheWritersOfSearchItemsToTheSharedPool(t *testing.T) {
	t.Parallel()
	const writers, pool, roles = "DISPATCH_SEARCH_ITEMS_WRITERS", "DISPATCH_POOL_SIZE_SHARED", "DISPATCH_ROLES"
	most := strconv.Itoa(store.SearchItemsWritersMost)
	enough := store.SearchItemsWritersMost + store.IndexBuildConnections + searchItemsWritersLeave
	refusedWith(t, map[string]string{writers: most, pool: strconv.Itoa(enough - 1), roles: "worker"}, writers+"="+most+": each writer holds a connection of the shared pool")
	for _, overrides := range []map[string]string{
		{writers: most, pool: strconv.Itoa(enough), roles: "worker"},
		{writers: most, roles: "worker"},
		{writers: most, pool: strconv.Itoa(enough - 1), roles: "api,rooms"},
		{writers: "1", pool: strconv.Itoa(store.IndexBuildConnections + 3), roles: "worker"},
	} {
		if _, err := resolveBootConfig(bootEnvironment(overrides)); err != nil {
			t.Errorf("resolveBootConfig(%v) refused the boot: %v, want it to boot", overrides, err)
		}
	}
}

func TestTheBootHoldsTheMeaningSlotsToTheSharedPool(t *testing.T) {
	t.Parallel()
	const slots, pool, roles = "DISPATCH_MEANING_SLOTS", "DISPATCH_POOL_SIZE_SHARED", "DISPATCH_ROLES"
	fits := (defaultSharedPoolSize - store.IndexBuildConnections) / core.MeaningSlotConnections
	over := strconv.Itoa(fits + 1)
	enough := (fits+1)*core.MeaningSlotConnections + store.IndexBuildConnections
	defaults := core.DefaultMeaningSlots*core.MeaningSlotConnections + store.IndexBuildConnections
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
		{name: "one slot more in a process that builds no index", env: map[string]string{slots: over, roles: "api,rooms"}},
		{name: "a pool that serves one slot more only where no index builds", env: map[string]string{
			slots: over, pool: strconv.Itoa(enough - store.IndexBuildConnections), roles: "api,rooms"}},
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

// TestTheDefaultMeaningSlotsFitTheDefaultPoolOfEveryRoleSet: with neither setting given, no role set
// is refused or warned. The most slots the boot then accepts is a fifth of the shared pool the
// process opens, 48 connections, or 42 where the roles include worker.
func TestTheDefaultMeaningSlotsFitTheDefaultPoolOfEveryRoleSet(t *testing.T) {
	t.Parallel()
	const slots, roles = "DISPATCH_MEANING_SLOTS", "DISPATCH_ROLES"
	for set, most := range map[string]int{
		"api": 9, "api,rooms": 9, "api,worker": 8, "all": 8, "rooms": 0, "worker": 0, "rooms,worker": 0,
	} {
		t.Run(set, func(t *testing.T) {
			t.Parallel()
			logged := &logtest.Recorder{}
			problems := settingProblems{logger: slog.New(logged)}
			collectBootConfig(bootEnvironment(map[string]string{roles: set}), &problems)
			if problems.first() != nil || len(logged.Records()) != 0 {
				t.Errorf("the boot refuses %v and logged %d lines, want neither", problems.first(), len(logged.Records()))
			}
			if most == 0 {
				return
			}
			for count, refuses := range map[int]bool{most: false, most + 1: true} {
				problems := settingProblems{logger: slog.New(&logtest.Recorder{})}
				collectBootConfig(bootEnvironment(map[string]string{roles: set, slots: strconv.Itoa(count)}), &problems)
				if refused := problems.has(slots); refused != refuses {
					t.Errorf("%d slots: refused %t (%v), want %t", count, refused, problems.first(), refuses)
				}
			}
		})
	}
}
