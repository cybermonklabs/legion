package main

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": " 05341243 "})
		if boot.VerdictAppID != "5341243" {
			t.Errorf("legacy VerdictAppID = %q, want %q", boot.VerdictAppID, "5341243")
		}
		logged := &logtest.Recorder{}
		logtest.SetDefault(t, logged)
		for _, value := range []string{"x", "0", "-1", "5341243x", "5 341 243"} {
			start := len(logged.Records())
			if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": value}); boot.VerdictAppID != value {
				t.Errorf("legacy %q: VerdictAppID = %q, want an unmatched value", value, boot.VerdictAppID)
			}
			// The default logger also carries records unrelated to this setting.
			slog.Warn("dispatch: unrelated setting warning", "value", value)
			records := logged.Records()[start:]
			// Count every record that names the setting before checking its fields, so a second
			// diagnostic with a wrong level or value fails rather than being skipped.
			matches := 0
			for _, record := range records {
				if !strings.Contains(record.Message, "DISPATCH_REVIEWER_APP_ID") {
					continue
				}
				matches++
				var got slog.Value
				record.Attrs(func(attribute slog.Attr) bool {
					if attribute.Key == "value" {
						got = attribute.Value
						return false
					}
					return true
				})
				if record.Level != slog.LevelWarn || !got.Equal(slog.StringValue(value)) {
					t.Errorf("invalid legacy value %q: record level = %v, value = %v, want %v and %q", value, record.Level, got, slog.LevelWarn, value)
				}
			}
			if matches != 1 {
				t.Errorf("invalid legacy value %q: got %d matching records in %v, want exactly one", value, matches, records)
			}
		}
		// The former setting supplies the same verdict App ID as the current setting.
		_, url := testnats.Start(t)
		_, pemText := githubtest.Key(t)
		reconciler, err := ciReconciler(connectSettingsBus(t, url), &store.Store{},
			&auth.AppConfig{ClientID: "Iv1.reviewer", PEM: pemText}, "", boot.VerdictAppID, cireconcile.Interval, &registeredInstance{}, nil, newCIVerifyWatch())
		if err != nil || reconciler == nil {
			t.Fatalf("build the CI reconcile pass: %+v, %v", reconciler, err)
		}
		if reconciler.VerdictAppID != "5341243" {
			t.Errorf("the pass's VerdictAppID = %q, want %q", reconciler.VerdictAppID, "5341243")
		}
	},
	"DISPATCH_VERDICT_APP_ID": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.VerdictAppID != "" {
			t.Errorf("unset: VerdictAppID = %q, want empty, which leaves no verdict App's suites out by name", boot.VerdictAppID)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "  "}); boot.VerdictAppID != "" {
			t.Errorf("blank: VerdictAppID = %q, want empty", boot.VerdictAppID)
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": " 5341240 ", "DISPATCH_REVIEWER_APP_ID": "5341243"})
		if boot.VerdictAppID != "5341240" {
			t.Errorf("VerdictAppID = %q, want %q", boot.VerdictAppID, "5341240")
		}
		for _, value := range []string{"x", "0", "-1", "5341240x", "5 341 240"} {
			refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": value}, "DISPATCH_VERDICT_APP_ID")
		}
		refusedWith(t, map[string]string{"DISPATCH_VERDICT_APP_ID": "x", "DISPATCH_REVIEWER_APP_ID": "5341243"}, "DISPATCH_VERDICT_APP_ID")
		// Its reader: the pass main starts, which leaves that App's suites out of the record.
		_, url := testnats.Start(t)
		_, pemText := githubtest.Key(t)
		reconciler, err := ciReconciler(connectSettingsBus(t, url), &store.Store{},
			&auth.AppConfig{ClientID: "Iv1.verdict", PEM: pemText}, "", boot.VerdictAppID, cireconcile.Interval, &registeredInstance{}, nil, newCIVerifyWatch())
		if err != nil || reconciler == nil {
			t.Fatalf("build the CI reconcile pass: %+v, %v", reconciler, err)
		}
		if reconciler.VerdictAppID != "5341240" {
			t.Errorf("the pass's VerdictAppID = %q, want %q", reconciler.VerdictAppID, "5341240")
		}
	},
	"DISPATCH_TEST_CI_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START unset: CIReconcileAtStart true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_AT_START": "1"}); !boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=1: CIReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_AT_START": "true"}); boot.CIReconcileAtStart {
			t.Error("DISPATCH_TEST_CI_RECONCILE_AT_START=true: CIReconcileAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_RECONCILE_AT_START")
	},
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.CIReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL unset: CIReconcileInterval = %v, want 0 (cireconcile.Interval's five minutes)", boot.CIReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                 "1",
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.CIReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_INTERVAL: CIReconcileInterval = %v, want %v", boot.CIReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.CIReconcilePassDeadline.IsZero() {
			t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE unset: CIReconcilePassDeadline = %q, want the zero value (the pass bound at its interval)", boot.CIReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": want.String()})
			if got := boot.CIReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q: CIReconcilePassDeadline = %q, want %q", want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": invalid},
				fmt.Sprintf("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE=%q (expected an RFC 3339 moment, or none for no end)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": "none"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE")
	},
})
