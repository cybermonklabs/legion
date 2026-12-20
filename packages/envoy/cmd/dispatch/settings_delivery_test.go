package main

import (
	"encoding/base64"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	// The cancel App's three settings reach the client main builds for the merge-group cancel:
	// its JWT names the client ID and is signed by the key, and its calls carry the App's ID.
	// TestCancelSettingsRefusePartialCredentials holds their refusals.
	"DISPATCH_CANCEL_APP_CLIENT_ID": func(t *testing.T) {
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": " Iv1.from-the-table "})
		if issuer, _ := cancelAppSigns(t, values, &key.PublicKey); issuer != "Iv1.from-the-table" {
			t.Errorf("the cancel App's JWT names %q, want Iv1.from-the-table", issuer)
		}
		t.Run("refusals", TestCancelSettingsRefusePartialCredentials)
	},
	"DISPATCH_CANCEL_APP_ID": func(t *testing.T) {
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_ID": " 4343 "})
		if _, appID := cancelAppSigns(t, values, &key.PublicKey); appID != 4343 {
			t.Errorf("the cancel App's calls carry App ID %d, want 4343", appID)
		}
	},
	"DISPATCH_CANCEL_APP_PEM_B64": func(t *testing.T) {
		// cancelAppSigns checks the JWT's signature against the key, given as its base64 here.
		key, pemText := githubtest.Key(t)
		values := cancelEnvironment(base64.StdEncoding.EncodeToString([]byte(pemText)), nil)
		if issuer, _ := cancelAppSigns(t, values, &key.PublicKey); issuer != "Iv1.cancel" {
			t.Errorf("the cancel App's JWT names %q, want Iv1.cancel", issuer)
		}
		t.Run("the dev sign-in fence", TestCancelCredentialsRespectDevSignInFence)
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
		// Its reader, the bot's pauses under the setting, is every whole-process merge bot proof
		// (startMergeBotRuntime).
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
})
