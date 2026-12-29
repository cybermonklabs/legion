package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_TEST_SETTLE_DELAY": func(t *testing.T) {
		const longDelay = 30 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":        "1",
			"DISPATCH_TEST_SETTLE_DELAY": longDelay.String(),
		})
		if boot.SettleDelay != longDelay {
			t.Errorf("DISPATCH_TEST_SETTLE_DELAY: SettleDelay = %v, want %v", boot.SettleDelay, longDelay)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": invalid},
				fmt.Sprintf("DISPATCH_TEST_SETTLE_DELAY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_SETTLE_DELAY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MARK_WAIT": func(t *testing.T) {
		const shortWait = 250 * time.Millisecond
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":     "1",
			"DISPATCH_TEST_MARK_WAIT": shortWait.String(),
		})
		if boot.MarkWait != shortWait {
			t.Errorf("DISPATCH_TEST_MARK_WAIT: MarkWait = %v, want %v", boot.MarkWait, shortWait)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MARK_WAIT": invalid},
				fmt.Sprintf("DISPATCH_TEST_MARK_WAIT=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_MARK_WAIT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_UNRECORDED_MARK_TTL": func(t *testing.T) {
		const shortTTL = 4 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_UNRECORDED_MARK_TTL": shortTTL.String(),
		})
		if boot.UnrecordedMarkTTL != shortTTL {
			t.Errorf("DISPATCH_TEST_UNRECORDED_MARK_TTL: UnrecordedMarkTTL = %v, want %v", boot.UnrecordedMarkTTL, shortTTL)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_UNRECORDED_MARK_TTL": invalid},
				fmt.Sprintf("DISPATCH_TEST_UNRECORDED_MARK_TTL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_UNRECORDED_MARK_TTL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_ROOM_QUERY_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.RoomQueryDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE unset: RoomQueryDeadline = %q, want the zero value (the room queries' 500 ms budget)", boot.RoomQueryDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 21, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": want.String()})
			if got := boot.RoomQueryDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q: RoomQueryDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "500ms", "0", "2026-12-21"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROOM_QUERY_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_ROOM_QUERY_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_ROOM_QUERY_DEADLINE")
	},
	"DISPATCH_TEST_STORE_DELIVERY_LIMIT": func(t *testing.T) {
		const name = "DISPATCH_TEST_STORE_DELIVERY_LIMIT"
		for raw, want := range map[string]time.Duration{"": 0, "90s": 90 * time.Second} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: raw})
			if got := documentDeps(boot, "https://dispatch.example", docs.Deps{}).StoreDeliveryLimit; got != want {
				t.Errorf("%s=%q: the document service's StoreDeliveryLimit = %s, want %s", name, raw, got, want)
			}
		}
		for _, invalid := range []string{"0", "-1s", "soon"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "90s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_EDIT_NOTICE_QUIET": func(t *testing.T) {
		const shortQuiet = 3 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":             "1",
			"DISPATCH_TEST_EDIT_NOTICE_QUIET": shortQuiet.String(),
		})
		if boot.EditNoticeQuiet != shortQuiet {
			t.Errorf("DISPATCH_TEST_EDIT_NOTICE_QUIET: EditNoticeQuiet = %v, want %v", boot.EditNoticeQuiet, shortQuiet)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EDIT_NOTICE_QUIET": invalid},
				fmt.Sprintf("DISPATCH_TEST_EDIT_NOTICE_QUIET=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_EDIT_NOTICE_QUIET": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_BLOCK_INDEX_WAKE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_TEST_BLOCK_INDEX_WAKE": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		if boot := resolveWith(t, map[string]string{}); boot.BlockIndexTestWake {
			t.Error("the block-index wake is enabled without a test setting")
		}
		if boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_BLOCK_INDEX_WAKE": "1",
		}); !boot.BlockIndexTestWake {
			t.Error("the test setting did not enable the block-index wake")
		}
	},
	"DISPATCH_TEST_HOLD_DECISIONS_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}); !boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=1: HoldDecisionsStep false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_DECISIONS_STEP": "true"}); boot.HoldDecisionsStep {
			t.Error("DISPATCH_TEST_HOLD_DECISIONS_STEP=true: HoldDecisionsStep true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOLD_DECISIONS_STEP": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_MAX_LIVE_ROOMS": func(t *testing.T) {
		documentCapReachesTheService(t, "DISPATCH_MAX_LIVE_ROOMS", func(rooms, _ int) int { return rooms })
	},
	"DISPATCH_MAX_DOC_CONNECTIONS": func(t *testing.T) {
		documentCapReachesTheService(t, "DISPATCH_MAX_DOC_CONNECTIONS", func(_, connections int) int { return connections })
	},
	"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.SettlementResumePeriod != 0 {
			t.Errorf("unset %s = %s, want 0 to keep the production cadence", name, boot.SettlementResumePeriod)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "5s"})
		if boot.SettlementResumePeriod != 5*time.Second {
			t.Errorf("%s: period = %s, want 5s", name, boot.SettlementResumePeriod)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "5s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
