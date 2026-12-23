package main

import (
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_BACKLINK_COUNT_PASSES": TestTheCountPassesSetting,
	"DISPATCH_TEST_BACKLINK_WORKER": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BACKLINK_WORKER": "0"}); !boot.BacklinkWorkerOff {
			t.Error("DISPATCH_TEST_BACKLINK_WORKER=0: BacklinkWorkerOff false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BACKLINK_WORKER": "1"}); boot.BacklinkWorkerOff {
			t.Error("DISPATCH_TEST_BACKLINK_WORKER=1: BacklinkWorkerOff true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.BacklinkWorkerOff {
			t.Error("unset: BacklinkWorkerOff true")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BACKLINK_WORKER": "off"}, `DISPATCH_TEST_BACKLINK_WORKER="off" (expected 0 or 1)`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_BACKLINK_WORKER": "0"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_BACKLINK_WORKER")
	},
	"DISPATCH_TEST_BACKLINK_HOLD_ISSUES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BACKLINK_HOLD_ISSUES": "ACME-1, ACME-12"}); !slices.Equal(boot.BacklinkHoldIssues, []string{"ACME-1", "ACME-12"}) {
			t.Errorf("DISPATCH_TEST_BACKLINK_HOLD_ISSUES=ACME-1, ACME-12: BacklinkHoldIssues %q", boot.BacklinkHoldIssues)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.BacklinkHoldIssues != nil {
			t.Errorf("unset: BacklinkHoldIssues %q", boot.BacklinkHoldIssues)
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BACKLINK_HOLD_ISSUES": "ACME-1,,ACME-2"},
			`DISPATCH_TEST_BACKLINK_HOLD_ISSUES="ACME-1,,ACME-2" (expected issue keys separated by commas)`)
		refusedWith(t, map[string]string{"DISPATCH_TEST_BACKLINK_HOLD_ISSUES": "ACME-1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_BACKLINK_HOLD_ISSUES")
	},
})

// TestTheCountPassesSetting holds DISPATCH_BACKLINK_COUNT_PASSES, how many count passes the
// backlink count's fill runs at once across the processes of a definition: unset, it is the
// default the settings table names, the one this build ships; 8 is 8; 0, 9 and a word refuse the
// start, naming the setting. A process whose shared pool is 2 connections, a test process at
// store.MinBudget, runs 1 pass whatever the setting, and logs it; one at production's sizes runs
// the setting's 8.
func TestTheCountPassesSetting(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_BACKLINK_COUNT_PASSES"
	at := slices.IndexFunc(settings(), func(row setting) bool { return row.Name == name })
	if at < 0 {
		t.Fatalf("the settings table has no row %s", name)
	}
	shipped, err := strconv.Atoi(strings.Trim(settings()[at].Default, "`"))
	if err != nil {
		t.Fatalf("the default of %s, %q, is no number of passes: %v", name, settings()[at].Default, err)
	}
	if boot := resolveWith(t, nil); boot.BacklinkCountPasses != shipped {
		t.Errorf("unset: BacklinkCountPasses = %d, want the default the table names, %d", boot.BacklinkCountPasses, shipped)
	}
	if boot := resolveWith(t, map[string]string{name: "8"}); boot.BacklinkCountPasses != 8 {
		t.Errorf("%s=8: BacklinkCountPasses = %d, want 8", name, boot.BacklinkCountPasses)
	}
	for _, value := range []string{"0", "9", "three"} {
		refusedWith(t, map[string]string{name: value}, name+`="`+value+`" (expected a whole number from 1 to 8)`)
	}

	smallest, err := store.ScaledPoolSizes(store.MinBudget())
	if err != nil || smallest.Shared != 2 {
		t.Fatalf("the pool sizes of a process at store.MinBudget: shared %d (%v), want 2", smallest.Shared, err)
	}
	logged := &logtest.Recorder{}
	if passes := backlinkFillPasses(8, smallest.Shared, slog.New(logged)); passes != 1 {
		t.Errorf("a process whose shared pool is 2 runs %d passes of %s=8, want 1", passes, name)
	}
	logs, found := []string{}, false
	for _, record := range logged.Records() {
		logs = append(logs, record.Message)
		record.Attrs(func(attr slog.Attr) bool {
			found = found || record.Message == "dispatch: backlink count fill passes" && attr.Key == "passes" && attr.Value.Int64() == 1
			return true
		})
	}
	if !found {
		t.Errorf("a process whose shared pool is 2 logged %q, want `dispatch: backlink count fill passes` with passes=1", logs)
	}

	production, err := store.ScaledPoolSizes(store.ConnectionsPerTestProcess)
	if err != nil {
		t.Fatalf("the pool sizes of a process at production's budget: %v", err)
	}
	if passes := backlinkFillPasses(8, production.Shared, slog.New(slog.DiscardHandler)); passes != 8 {
		t.Errorf("a process whose shared pool is %d runs %d passes of %s=8, want 8", production.Shared, passes, name)
	}
}
