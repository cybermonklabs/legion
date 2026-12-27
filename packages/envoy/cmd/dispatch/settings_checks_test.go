package main

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_VERDICT_APP_ID": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.VerdictAppID != "" {
			t.Errorf("unset: VerdictAppID = %q, want empty, which trusts no tester or architect run", boot.VerdictAppID)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "  "}); boot.VerdictAppID != "" {
			t.Errorf("blank: VerdictAppID = %q, want empty", boot.VerdictAppID)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": " 05341240 "}); boot.VerdictAppID != "5341240" {
			t.Errorf("VerdictAppID = %q, want %q", boot.VerdictAppID, "5341240")
		}
		for _, value := range []string{"x", "0", "-1", "5341240x", "5 341 240"} {
			refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": value}, "DISPATCH_VERDICT_APP_ID")
		}
		refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "x", "DISPATCH_REVIEWER_APP_ID": "5341243"}, "DISPATCH_VERDICT_APP_ID")
	},
	"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) {
		logged := &logtest.Recorder{}
		logtest.SetDefault(t, logged)
		if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": "5341243"}); boot.VerdictAppID != "" {
			t.Errorf("DISPATCH_REVIEWER_APP_ID alone: VerdictAppID = %q, want empty", boot.VerdictAppID)
		}
		warned := 0
		for _, record := range logged.Records() {
			if record.Level == slog.LevelWarn && strings.Contains(record.Message, "DISPATCH_REVIEWER_APP_ID is no longer read") {
				warned++
			}
		}
		if warned != 1 {
			t.Errorf("DISPATCH_REVIEWER_APP_ID set: %d warnings that it is no longer read in %v, want one", warned, logged.Records())
		}
	},
	"DISPATCH_TEST_CI_RECONCILE_AT_START": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_AT_START"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CIReconcileAtStart {
			t.Errorf("%s unset: CIReconcileAtStart true", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.CIReconcileAtStart {
			t.Errorf("%s=1: CIReconcileAtStart false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.CIReconcileAtStart {
			t.Errorf("%s=true: CIReconcileAtStart true, want only 1 to set it", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_INTERVAL"
		if boot := resolveWith(t, nil); boot.CIReconcileInterval != 0 {
			t.Errorf("%s unset: CIReconcileInterval = %v, want zero to use the production interval", name, boot.CIReconcileInterval)
		}
		const quick = 2 * time.Second
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: quick.String()}); boot.CIReconcileInterval != quick {
			t.Errorf("%s: CIReconcileInterval = %v, want %v", name, boot.CIReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid}, fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		const name = "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.CIReconcilePassDeadline.IsZero() {
			t.Errorf("%s unset: CIReconcilePassDeadline = %q, want zero", name, boot.CIReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.CIReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("%s=%q: CIReconcilePassDeadline = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
})
