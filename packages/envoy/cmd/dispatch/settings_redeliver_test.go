package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_REDELIVERY_HOOK": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.RedeliveryHook != "" {
			t.Errorf("unset: RedeliveryHook = %q, want the App hook's empty name", boot.RedeliveryHook)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_REDELIVERY_HOOK": " other-app "}); boot.RedeliveryHook != "other-app" {
			t.Errorf("RedeliveryHook = %q, want other-app", boot.RedeliveryHook)
		}
		for _, value := range []string{"two.tokens", "a b", strings.Repeat("h", 65), "guid"} {
			refusedWith(t, map[string]string{"DISPATCH_REDELIVERY_HOOK": value}, "DISPATCH_REDELIVERY_HOOK")
			var out bytes.Buffer
			if code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, envGetter(map[string]string{
				"DATABASE_URL":             "postgres://dispatch@127.0.0.1:1/nonexistent",
				"DISPATCH_REDELIVERY_HOOK": value,
			}), &out); code != 2 || !strings.Contains(out.String(), "redeliver-webhooks: DISPATCH_REDELIVERY_HOOK: ") {
				t.Errorf("redeliver-webhooks with DISPATCH_REDELIVERY_HOOK=%q: exit %d, %q; want 2 and the refusal naming the setting", value, code, out.String())
			}
		}
		// Its readers: the server's sweep, and redeliver-webhooks, which decides only the
		// deliveries of the hook it names. The bucket holds an open delivery of that hook and one
		// of the App hook, each due, and GitHub lists neither.
		_, url := testnats.Start(t)
		client := connectSettingsBus(t, url)
		database := storetest.Open(t)
		key, pemText := githubtest.Key(t)
		app := &auth.AppConfig{ClientID: "Iv1.hooked", PEM: pemText}
		sweeper, err := webhookSweeper(client, database, app, "", 1, resolveWith(t, map[string]string{"DISPATCH_REDELIVERY_HOOK": "other-app"}).RedeliveryHook, 0, nil)
		if err != nil || sweeper.Hook != "other-app" {
			t.Fatalf("the server's sweep keeps the hook %q (%v), want other-app", sweeper.Hook, err)
		}
		state, err := redeliver.OpenState(t.Context(), client.Conn, client.JS(), 1)
		if err != nil {
			t.Fatalf("open the redelivery bucket: %v", err)
		}
		// A hook's records are keyed under it (redeliver's Sweeper.key): a change of that layout
		// leaves guid-other unread and fails this case.
		for key, guid := range map[string]string{"other-app.guid.guid-other": "guid-other", "guid.guid-app": "guid-app"} {
			value, err := json.Marshal(map[string]any{"attempts": 0, "refusals": 0, "delivery": map[string]any{
				"id": 7, "guid": guid, "delivered_at": time.Now().Add(-30 * time.Minute).UTC(), "redelivery": false,
				"status": "Invalid HTTP Response: 503", "status_code": 503, "event": "check_run", "action": "completed", "repository_id": 1,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := state.Put(key, value); err != nil {
				t.Fatalf("write the record of %s: %v", guid, err)
			}
		}
		github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.hooked", nil)
		var stdout logtest.Buffer
		var stderr bytes.Buffer
		code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
			"NATS_URLS":                url,
			"DATABASE_URL":             database.Pool.Config().ConnString(),
			"XDG_CONFIG_HOME":          t.TempDir(),
			"DISPATCH_APP_CLIENT_ID":   "Iv1.hooked",
			"DISPATCH_APP_PEM_B64":     pemText,
			"DISPATCH_GITHUB_API_BASE": github.URL(),
			"DISPATCH_REDELIVERY_HOOK": "other-app",
		}), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "guid-other") || strings.Contains(stdout.String(), "guid-app") {
			t.Errorf("redeliver-webhooks over the hook other-app: exit %d, stdout %q, stderr %q; want 0 and guid-other decided alone", code, stdout.String(), stderr.String())
		}
	},
	"DISPATCH_TEST_REDELIVERY_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.RedeliveryInterval != 0 {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL unset: RedeliveryInterval = %v, want 0 (redeliver.Interval's two minutes)", boot.RedeliveryInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":               "1",
			"DISPATCH_TEST_REDELIVERY_INTERVAL": quick.String(),
		})
		if boot.RedeliveryInterval != quick {
			t.Errorf("DISPATCH_TEST_REDELIVERY_INTERVAL: RedeliveryInterval = %v, want %v", boot.RedeliveryInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_REDELIVERY_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_REDELIVERY_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_REDELIVERY_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
})
