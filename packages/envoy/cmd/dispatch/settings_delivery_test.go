package main

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CANCEL_APP_CLIENT_ID": func(t *testing.T) {
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": " Iv1.from-the-table "})
		if issuer, _ := cancelAppSigns(t, values, &key.PublicKey); issuer != "Iv1.from-the-table" {
			t.Errorf("the cancel App's JWT names %q, want Iv1.from-the-table", issuer)
		}
	},
	"DISPATCH_CANCEL_APP_ID": func(t *testing.T) {
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_ID": " 4343 "})
		if _, appID := cancelAppSigns(t, values, &key.PublicKey); appID != 4343 {
			t.Errorf("the cancel App's calls carry App ID %d, want 4343", appID)
		}
	},
	"DISPATCH_CANCEL_APP_PEM_B64": func(t *testing.T) {
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(base64.StdEncoding.EncodeToString([]byte(pemText)), nil)
		if issuer, _ := cancelAppSigns(t, values, &key.PublicKey); issuer != "Iv1.cancel" {
			t.Errorf("the cancel App's JWT names %q, want Iv1.cancel", issuer)
		}
	},
	"DISPATCH_TEST_RECONCILE_AT_START": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "1"}); !boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=1: ReconcileAtStart false")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "true"}); boot.ReconcileAtStart {
			t.Error("DISPATCH_TEST_RECONCILE_AT_START=true: ReconcileAtStart true, want only 1 to set it")
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_MERGE_BOT_FAST": func(t *testing.T) {
		const name = "DISPATCH_TEST_MERGE_BOT_FAST"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.MergeBotFast {
			t.Errorf("%s unset: MergeBotFast true", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.MergeBotFast {
			t.Errorf("%s=1: MergeBotFast false", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "true"}); boot.MergeBotFast {
			t.Errorf("%s=true: MergeBotFast true, want only 1 to set it", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.DeliveryReconcileInterval != 0 {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL unset: DeliveryReconcileInterval = %v, want 0 (delivery.ReconcileInterval's five minutes)", boot.DeliveryReconcileInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": quick.String(),
		})
		if boot.DeliveryReconcileInterval != quick {
			t.Errorf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL: DeliveryReconcileInterval = %v, want %v", boot.DeliveryReconcileInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.ParentPullRequestReadEvery != 0 {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY unset: ParentPullRequestReadEvery = %v, want 0 (delivery.ParentPullRequestReadEvery's hour)", boot.ParentPullRequestReadEvery)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":                          "1",
			"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": quick.String(),
		})
		if boot.ParentPullRequestReadEvery != quick {
			t.Errorf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY: ParentPullRequestReadEvery = %v, want %v", boot.ParentPullRequestReadEvery, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": invalid},
				fmt.Sprintf("DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.DeliveryReconcilePassDeadline.IsZero() {
			t.Errorf("%s unset: DeliveryReconcilePassDeadline = %q, want the zero value (the pass bound at its interval)", name, boot.DeliveryReconcilePassDeadline)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.DeliveryReconcilePassDeadline; got.String() != want.String() {
				t.Errorf("%s=%q: DeliveryReconcilePassDeadline = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "90s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_SHORT_HOLDS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_SHORT_HOLDS"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.DeliveryShortHolds {
			t.Errorf("%s=1 did not select shorter delivery holds", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.DeliveryShortHolds {
			t.Errorf("%s unset selected shorter delivery holds", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS": func(t *testing.T) {
		const name = "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1"}); !boot.DeliveryStandbyReports {
			t.Errorf("%s=1 did not select reports of every standby decision", name)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.DeliveryStandbyReports {
			t.Errorf("%s unset did not keep the normal reporting interval", name)
		}
		refusedWith(t, map[string]string{name: "1"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
})
