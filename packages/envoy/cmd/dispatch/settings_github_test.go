package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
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
		key, pkcs1 := githubtest.Key(t)
		pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}))
		encoded := base64.StdEncoding.EncodeToString([]byte(pkcs1))
		var wrapped strings.Builder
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
			want        string
			refusal     []string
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
		if _, _, err := loadApp(t, map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_ID": "app"}); err == nil || !strings.Contains(err.Error(), `DISPATCH_APP_ID="app" (expected the GitHub App's numeric ID)`) {
			t.Errorf("not an integer: err = %v, want the integer rule's refusal naming DISPATCH_APP_ID", err)
		}
		if clientID, source, err := loadApp(t, map[string]string{"DISPATCH_APP_ID": "app"}); err != nil || clientID != "Iv1.file" || !strings.HasPrefix(source, "file:") {
			t.Errorf("a leftover DISPATCH_APP_ID beside app.json: client %q from %q, %v; want app.json's App and no refusal", clientID, source, err)
		}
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
		t.Setenv("HOME", t.TempDir())
		var noApp bytes.Buffer
		code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(map[string]string{
			"NATS_URLS":       url,
			"DATABASE_URL":    database.Pool.Config().ConnString(),
			"XDG_CONFIG_HOME": t.TempDir(),
			"DISPATCH_APP_ID": "4242",
		}), &noApp, &stderr)
		if want := "redeliver-webhooks: no GitHub App private key (DISPATCH_APP_PEM_B64) to sign with\n"; code != 1 || noApp.String() != want {
			t.Errorf("redeliver-webhooks with no App: exit %d, stdout %q; want 1 and %q", code, noApp.String(), want)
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
	"DISPATCH_GITHUB_API_BASE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": " http://127.0.0.1:9022 "}); boot.GitHubAPIBase != "http://127.0.0.1:9022" {
			t.Errorf("GitHubAPIBase = %q", boot.GitHubAPIBase)
		}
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
	"DISPATCH_TEST_RATE_READING_BEFORE_RESET": func(t *testing.T) {
		const name = "DISPATCH_TEST_RATE_READING_BEFORE_RESET"
		if boot := resolveWith(t, nil); boot.RateReadingBeforeReset != 0 {
			t.Errorf("%s unset: RateReadingBeforeReset = %v, want 0 (the default lead)", name, boot.RateReadingBeforeReset)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "60s"}); boot.RateReadingBeforeReset != time.Minute {
			t.Errorf("%s=60s: RateReadingBeforeReset = %v, want 60s", name, boot.RateReadingBeforeReset)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"},
			name+`="61s" (expected at most 1m0s`)
		refusedWith(t, map[string]string{name: "60s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
	"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD": func(t *testing.T) {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		if boot := resolveWith(t, nil); boot.GitHubRatePublishPeriod != 0 {
			t.Fatalf("without %s: period = %s, want the production default", name, boot.GitHubRatePublishPeriod)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "1s"}); boot.GitHubRatePublishPeriod != time.Second {
			t.Errorf("%s=1s: period = %s, want 1s", name, boot.GitHubRatePublishPeriod)
		}
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "0s"}, "expected a positive Go duration")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"}, "expected at most 1m0s")
	},
	"DISPATCH_GITHUB_READ_BROKER_PROFILE": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_GITHUB_READ_REPOSITORY": "example/widgets"}, "DISPATCH_GITHUB_READ_BROKER_PROFILE")
	},
	"DISPATCH_GITHUB_READ_REPOSITORY": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ"}, "DISPATCH_GITHUB_READ_REPOSITORY")
	},
	"DISPATCH_GITHUB_READ_BROKER_SERVICE": func(t *testing.T) {
		refusedWith(t, map[string]string{
			"DISPATCH_GITHUB_READ_BROKER_PROFILE": "EXAMPLE_GITHUB_READ",
			"DISPATCH_GITHUB_READ_REPOSITORY":     "example/widgets",
		}, "DISPATCH_GITHUB_READ_BROKER_SERVICE")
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
