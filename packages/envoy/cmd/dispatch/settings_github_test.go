package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_APP_CLIENT_ID": func(t *testing.T) {
		if clientID, source, err := loadApp(t, map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env"}); err != nil || clientID != "Iv1.env" || source != "env" {
			t.Errorf("set: client %q from %q, %v; want the variable over app.json", clientID, source, err)
		}
		if clientID, source, err := loadApp(t, nil); err != nil || clientID != "Iv1.file" || !strings.HasPrefix(source, "file:") {
			t.Errorf("unset: client %q from %q, %v; want app.json's", clientID, source, err)
		}
	},
	"DISPATCH_APP_PEM_B64": func(t *testing.T) {
		// The variable holds the App's PEM as GKE Secret Sync copies it from Secret Manager,
		// or the base64 of that PEM; a key that does not parse is refused at load, naming the
		// variable and the form it came in, and never quoting the value.
		key, pkcs1 := githubtest.Key(t)
		pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}))
		encoded := base64.StdEncoding.EncodeToString([]byte(pkcs1))
		var wrapped strings.Builder // base64 as the base64 command prints it: 76 columns a line
		for rest := encoded; rest != ""; {
			line := rest[:min(76, len(rest))]
			rest = rest[len(line):]
			wrapped.WriteString(line + "\n")
		}
		garbageArmour := strings.Join([]string{
			"----", "-BEGIN RSA PRIVATE KEY-----\n",
			"bm90IGEga2V5\n",
			"----", "-END RSA PRIVATE KEY-----\n",
		}, "")
		load := func(value string) (*auth.AppConfig, error) {
			values := map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_PEM_B64": value}
			app, _, err := loadAppCredentials(envGetter(values), t.TempDir())
			return app, err
		}
		for _, tc := range []struct {
			name, value string
			want        string   // the PEM the App holds, when it loads
			refusal     []string // what the error names, when it is refused
		}{
			{name: "a plain PEM", value: pkcs1, want: pkcs1},
			{name: "base64 of the PEM", value: encoded, want: pkcs1},
			{name: "base64 wrapped at 76 columns", value: wrapped.String(), want: pkcs1},
			{name: "a PKCS8 plain PEM", value: pkcs8, want: pkcs8},
			{name: "not base64", value: "not base64!", refusal: []string{"DISPATCH_APP_PEM_B64"}},
			{name: "base64 of no key", value: base64.StdEncoding.EncodeToString([]byte("app private key")), refusal: []string{"DISPATCH_APP_PEM_B64", "base64 of a PEM"}},
			{name: "PEM armour around garbage", value: garbageArmour, refusal: []string{"DISPATCH_APP_PEM_B64", "plain PEM"}},
			{name: "empty or unset"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				app, err := load(tc.value)
				if tc.refusal == nil {
					if err != nil || app == nil || app.PEM != tc.want {
						t.Fatalf("err = %v, App loaded %t, PEM as given %t; want an App holding the case's PEM", err, app != nil, app != nil && app.PEM == tc.want)
					}
					if tc.want != "" {
						if _, err := githubappjwt.ParseKey(app.PEM); err != nil {
							t.Errorf("the App's PEM does not parse: %v", err)
						}
					}
					return
				}
				if err == nil {
					t.Fatalf("app %+v; want a refusal naming %q", app, tc.refusal)
				}
				for _, want := range tc.refusal {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("err = %v, want it to name %q", err, want)
					}
				}
				// No part of the value or of the key reaches the message: neither whole,
				// nor any of their lines.
				for _, text := range []string{tc.value, pkcs1, pkcs8, encoded} {
					for _, part := range append([]string{text}, strings.Split(text, "\n")...) {
						if part = strings.TrimSpace(part); part != "" && strings.Contains(err.Error(), part) {
							t.Errorf("err = %v quotes %q", err, part)
						}
					}
				}
			})
		}
	},
	"DISPATCH_APP_ID": func(t *testing.T) {
		app, _, err := loadAppCredentials(envGetter(map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_ID": "4242"}), t.TempDir())
		if err != nil || app.ID != 4242 {
			t.Errorf("app %+v, %v", app, err)
		}
		if _, _, err := loadApp(t, map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_ID": "app"}); err == nil || !strings.Contains(err.Error(), "DISPATCH_APP_ID") {
			t.Errorf("not an integer: err = %v, want a refusal naming DISPATCH_APP_ID", err)
		}
		// redeliver-webhooks runs apart from the server, often for another App than the server's
		// own, so its App's limits are held and recorded under that App's own scope.
		_, url := testnats.Start(t)
		database := storetest.Open(t)
		key, pemText := githubtest.Key(t)
		github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.other", nil)
		github.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
		var stdout logtest.Buffer
		var stderr bytes.Buffer
		runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(map[string]string{
			"NATS_URLS":                url,
			"DATABASE_URL":             database.Pool.Config().ConnString(),
			"XDG_CONFIG_HOME":          t.TempDir(),
			"DISPATCH_APP_CLIENT_ID":   "Iv1.other",
			"DISPATCH_APP_PEM_B64":     pemText,
			"DISPATCH_APP_ID":          "4242",
			"DISPATCH_GITHUB_API_BASE": github.URL(),
		}), &stdout, &stderr)
		limits := ratelimit.New(database.Pool)
		own, _, ownErr := limits.Wait(t.Context(), githubapp.AppIDScope(4242))
		primary, _, primaryErr := limits.Wait(t.Context(), githubapp.AppScope)
		if ownErr != nil || primaryErr != nil || own == 0 || primary != 0 {
			t.Errorf("redeliver-webhooks rate-limited as App 4242 recorded %s under its own scope and %s under the primary App's (%v, %v); want GitHub's wait under its own alone\nstdout %q\nstderr %q",
				own, primary, ownErr, primaryErr, stdout.String(), stderr.String())
		}
	},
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
	"DISPATCH_APP_SLUG": func(t *testing.T) {
		app, _, err := loadAppCredentials(envGetter(map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_SLUG": "table-slug"}), t.TempDir())
		if err != nil || app.Slug != "table-slug" {
			t.Errorf("app %+v, %v", app, err)
		}
	},
	"DISPATCH_APP_NAME": func(t *testing.T) {
		app, _, err := loadAppCredentials(envGetter(map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_NAME": "Table App"}), t.TempDir())
		if err != nil || app.Name != "Table App" {
			t.Errorf("app %+v, %v", app, err)
		}
	},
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
	"DISPATCH_GITHUB_API_BASE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": " http://127.0.0.1:9022 "}); boot.GitHubAPIBase != "http://127.0.0.1:9022" {
			t.Errorf("GitHubAPIBase = %q", boot.GitHubAPIBase)
		}
		// The origin the router's App calls go to: a sync of a project's architecture source
		// first looks up the App's installation on the repository there.
		t.Run("router", func(t *testing.T) {
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(context.Background(), `
					insert into projects (key, name, default_assignee) values ('ARCH', 'ARCH', 'alice');
					insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
					values ('ARCH', 'acme/arch', 'main', 1, '{"kind":"session","id":"test"}');
				`); err != nil {
				t.Fatalf("seed the architecture source: %v", err)
			}
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			app := &auth.AppConfig{ClientID: "Iv1.env", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
			called := make(chan string, 1)
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case called <- r.Method + " " + r.URL.Path:
				default:
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer github.Close()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/ARCH/architecture-sources/acme/arch/sync", nil)
			request.Header.Set("Authorization", "Bearer agent-token")
			response := httptest.NewRecorder()
			routerFor(t, resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": github.URL}), routes.AppContextOptions{App: app, Store: database}).ServeHTTP(response, request)
			select {
			case got := <-called:
				if got != "GET /repos/acme/arch/installation" {
					t.Errorf("the GitHub API DISPATCH_GITHUB_API_BASE names received %s, want the App's installation lookup", got)
				}
			default:
				t.Errorf("the sync answered %d %s, and the GitHub API DISPATCH_GITHUB_API_BASE names received no call", response.Code, response.Body.String())
			}
		})
	},
	// DISPATCH_CI_LOOPS reaches bootConfig, which startGitHubLoops starts the three loops or the
	// hold by (TestTheDefaultSettingRunsTheThreeLoops, TestAStoppedReplicaHoldsEachLoopsLock) and
	// the registry registers (processes.Instance.CILoops); intake needs ENVOY_MACHINE_ID, and every
	// other value is refused.
	"DISPATCH_CI_LOOPS": func(t *testing.T) {
		for _, value := range []string{"", "dispatch", " dispatch "} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_CI_LOOPS": value}); boot.CILoops != processes.CILoopsDispatch {
				t.Errorf("DISPATCH_CI_LOOPS=%q: CILoops = %q, want %q", value, boot.CILoops, processes.CILoopsDispatch)
			}
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_CI_LOOPS": "intake", "ENVOY_MACHINE_ID": "example-dispatch"})
		if boot.CILoops != processes.CILoopsIntake || boot.NATSMachineID != "example-dispatch" {
			t.Errorf("DISPATCH_CI_LOOPS=intake: CILoops = %q, NATSMachineID = %q, want %q and example-dispatch", boot.CILoops, boot.NATSMachineID, processes.CILoopsIntake)
		}
		for _, value := range []string{"Intake", "on", "processor"} {
			refusedWith(t, map[string]string{"DISPATCH_CI_LOOPS": value, "ENVOY_MACHINE_ID": "example-dispatch"}, fmt.Sprintf("DISPATCH_CI_LOOPS=%q (expected dispatch, intake or unset)", value))
		}
		if got := ciLoopsOf(boot.CILoops, true, true); got != (ciLoopsMember{Setting: "intake", CIReconcile: "off", CIVerify: "off", WebhookRedelivery: "off"}) {
			t.Errorf("/healthz's ci_loops under intake = %+v, want every loop off", got)
		}
		if got := ciLoopsOf(processes.CILoopsDispatch, true, true); got != (ciLoopsMember{Setting: "dispatch", CIReconcile: "on", CIVerify: "on", WebhookRedelivery: "on"}) {
			t.Errorf("/healthz's ci_loops under dispatch = %+v, want every loop on", got)
		}
	},
	// The link's settings reach the router through the boot (readGitHubLink, appContextOptions):
	// values given are trimmed, unset is GitHub's own origin and no callback or client secret,
	// and a URL of the wrong shape refuses the start naming the setting alone.
	"DISPATCH_GITHUB_WEB_ORIGIN": func(t *testing.T) {
		if link := appContextOptions(resolveWith(t, map[string]string{"DISPATCH_GITHUB_WEB_ORIGIN": " http://127.0.0.1:9023 "}), routes.AppContextOptions{}).GitHubLink; link.WebOrigin != "http://127.0.0.1:9023" {
			t.Errorf("set: the router's GitHub web origin is %q, want http://127.0.0.1:9023", link.WebOrigin)
		}
		if link := appContextOptions(resolveWith(t, nil), routes.AppContextOptions{}).GitHubLink; link.WebOrigin != "https://github.com" {
			t.Errorf("unset: the router's GitHub web origin is %q, want https://github.com", link.WebOrigin)
		}
		for _, refused := range []string{"https://github.com/login", "https://user:secret@github.com", "ftp://github.com", "https://github.com?x=1"} {
			refusedWith(t, map[string]string{"DISPATCH_GITHUB_WEB_ORIGIN": refused}, "DISPATCH_GITHUB_WEB_ORIGIN")
		}
	},
	"DISPATCH_GITHUB_LINK_CALLBACK_URL": func(t *testing.T) {
		const callback = "https://dispatch.example/auth/github/callback"
		if link := appContextOptions(resolveWith(t, map[string]string{"DISPATCH_GITHUB_LINK_CALLBACK_URL": " " + callback + " "}), routes.AppContextOptions{}).GitHubLink; link.CallbackURL != callback {
			t.Errorf("set: the router's link callback is %q, want %s", link.CallbackURL, callback)
		}
		if link := appContextOptions(resolveWith(t, nil), routes.AppContextOptions{}).GitHubLink; link.CallbackURL != "" {
			t.Errorf("unset: the router's link callback is %q, want none", link.CallbackURL)
		}
		for _, refused := range []string{"dispatch.example/auth/github/callback", "https://user:secret@dispatch.example/auth/github/callback", callback + "?next=/", callback + "#x"} {
			refusedWith(t, map[string]string{"DISPATCH_GITHUB_LINK_CALLBACK_URL": refused}, "DISPATCH_GITHUB_LINK_CALLBACK_URL")
		}
	},
	"DISPATCH_GITHUB_LINK_CLIENT_SECRET": func(t *testing.T) {
		const setting = "DISPATCH_GITHUB_LINK_CLIENT_SECRET"
		const secret = "github-link-not-a-secret"
		if link := appContextOptions(resolveWith(t, map[string]string{setting: " \t" + secret + "\n "}), routes.AppContextOptions{}).GitHubLink; link.ClientSecret != secret {
			t.Error("set: the router's link client secret does not match the trimmed setting")
		}
		for _, values := range []map[string]string{nil, {setting: ""}, {setting: " \t\n "}} {
			if link := appContextOptions(resolveWith(t, values), routes.AppContextOptions{}).GitHubLink; link.ClientSecret != "" {
				t.Error("unset or blank: the router holds a link client secret")
			}
		}
	},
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
})

func loadApp(t *testing.T, values map[string]string) (string, string, error) {
	t.Helper()
	appJSON := filepath.Dir(writeFile(t, "app.json", `{"clientId":"Iv1.file"}`))
	app, source, err := loadAppCredentials(envGetter(values), appJSON)
	if err != nil {
		return "", "", err
	}
	return app.ClientID, source.String(), nil
}
