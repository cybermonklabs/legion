package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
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
		key, pkcs1 := githubapptest.Key(t)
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
	},
	// Neither App id is read for anything: each reaches only the start's notice that it is set.
	"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) { requireUnreadSettingNoted(t, "DISPATCH_REVIEWER_APP_ID") },
	"DISPATCH_VERDICT_APP_ID":  func(t *testing.T) { requireUnreadSettingNoted(t, "DISPATCH_VERDICT_APP_ID") },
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
		key, pemText := githubapptest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_CLIENT_ID": " Iv1.from-the-table "})
		if issuer, _ := cancelAppSigns(t, values, &key.PublicKey); issuer != "Iv1.from-the-table" {
			t.Errorf("the cancel App's JWT names %q, want Iv1.from-the-table", issuer)
		}
		t.Run("refusals", TestCancelSettingsRefusePartialCredentials)
	},
	"DISPATCH_CANCEL_APP_ID": func(t *testing.T) {
		key, pemText := githubapptest.Key(t)
		values := cancelEnvironment(pemText, map[string]string{"DISPATCH_CANCEL_APP_ID": " 4343 "})
		if _, appID := cancelAppSigns(t, values, &key.PublicKey); appID != 4343 {
			t.Errorf("the cancel App's calls carry App ID %d, want 4343", appID)
		}
	},
	"DISPATCH_CANCEL_APP_PEM_B64": func(t *testing.T) {
		// cancelAppSigns checks the JWT's signature against the key, given as its base64 here.
		key, pemText := githubapptest.Key(t)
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

// requireUnreadSettingNoted holds name, which the server no longer reads, to the start's notice of
// it (noteUnreadSettings): set, whatever its value, the boot config resolves and the notice is one
// WARN line naming it and saying it is no longer read; unset, the notice logs nothing.
// TestABootThatSetsARetiredAppIDStartsAndLogsIt starts a server that sets both App ids.
func requireUnreadSettingNoted(t *testing.T, name string) {
	t.Helper()
	noted := func(values map[string]string) string {
		resolveWith(t, values)
		var logged strings.Builder
		noteUnreadSettings(bootEnvironment(values), slog.New(slog.NewTextHandler(&logged, nil)))
		return logged.String()
	}
	for _, value := range []string{"5341243", "not an App id"} {
		lines := noted(map[string]string{name: value})
		if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "level=WARN") || !strings.Contains(lines, "setting="+name) || !strings.Contains(lines, "no longer read") {
			t.Errorf("%s=%q: the notice logged %q, want one WARN line naming it and saying it is no longer read", name, value, lines)
		}
	}
	if lines := noted(nil); lines != "" {
		t.Errorf("%s unset: the notice logged %q, want nothing", name, lines)
	}
}
