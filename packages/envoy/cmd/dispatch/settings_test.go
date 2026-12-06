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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSettingsTableNamesEachVariableOnce(t *testing.T) {
	t.Parallel()
	name := regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)
	seen := map[string]bool{}
	for _, row := range settings {
		variables := []string{row.Name}
		if row.File {
			variables = append(variables, row.fileVariable())
		}
		for _, variable := range variables {
			if seen[variable] {
				t.Errorf("%s is in the settings table twice", variable)
			}
			seen[variable] = true
		}
		if !name.MatchString(row.Name) {
			t.Errorf("%q is not an environment variable name", row.Name)
		}
		if row.Required != "yes" && row.Required != "no" && !strings.HasPrefix(row.Required, "when ") {
			t.Errorf("%s: Required %q, want yes, no, or when <condition>", row.Name, row.Required)
		}
		if row.Description == "" || strings.Contains(row.Description, "\n") {
			t.Errorf("%s: Description %q, want one line", row.Name, row.Description)
		}
	}
	// A removed setting refuses startup, so it can never also be a row the server reads.
	for _, removed := range removedSettings {
		if seen[removed.Name] {
			t.Errorf("%s is both a settings row and a removed setting", removed.Name)
		}
		if !name.MatchString(removed.Name) || removed.Replacement == "" {
			t.Errorf("removed setting %+v, want a variable name and what replaced it", removed)
		}
	}
}

// The three decision-model settings are rows of the table, none required of a server that sets
// none of them and none with a value in its place: each defaults to empty, and the server starts
// with all three unset and no decision model.
func TestDecisionModelSettings(t *testing.T) {
	names := []string{"DISPATCH_DECISION_MODEL", "DISPATCH_DECISION_MODEL_ENDPOINT", "DISPATCH_DECISION_MODEL_TOKEN_FILE"}
	for _, name := range names {
		index := slices.IndexFunc(settings, func(row setting) bool { return row.Name == name })
		if index < 0 {
			t.Errorf("%s is no row of the settings table", name)
			continue
		}
		if row := settings[index]; row.Default != "" || row.File || row.Required == "yes" {
			t.Errorf("%s: Default %q, File %v, Required %q; want no default, no _FILE form, and not required", name, row.Default, row.File, row.Required)
		}
	}
	unset := envGetter(signInEnvironment(nil))
	for _, name := range names {
		if value, set := unset.lookup(name); set || value != "" {
			t.Errorf("%s reads %q, %v with nothing set, want empty", name, value, set)
		}
	}
	boot, err := resolveBootConfig(unset)
	if err != nil {
		t.Fatalf("a server with no decision setting refuses to start: %v", err)
	}
	if boot.Decision != (decisionConfig{}) {
		t.Fatalf("Decision = %+v with nothing set, want no decision model", boot.Decision)
	}
}

// `envoy-dispatch settings` is what the docs site's configuration reference is generated from, so
// it carries every row whole: the _FILE form by name, and null where a row has no default.
func TestSettingsSubcommandPrintsEveryRow(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(context.Background(), []string{"settings"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch settings: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Settings []settingEntry `json:"settings"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("decode %s: %v", stdout.String(), err)
	}
	if len(printed.Settings) != len(settings) {
		t.Fatalf("printed %d settings, want the table's %d", len(printed.Settings), len(settings))
	}
	for index, row := range settings {
		entry := printed.Settings[index]
		file, defaultValue := "", ""
		if entry.File != nil {
			file = *entry.File
		}
		if entry.Default != nil {
			defaultValue = *entry.Default
		}
		wantFile := ""
		if row.File {
			wantFile = row.Name + "_FILE"
		}
		if entry.Name != row.Name || file != wantFile || (entry.File != nil) != row.File || defaultValue != row.Default ||
			(entry.Default != nil) != (row.Default != "") || entry.Required != row.Required || entry.Description != row.Description {
			t.Errorf("printed %+v (file %q, default %q), want row %+v", entry, file, defaultValue, row)
		}
	}
}

func TestSettingValuesRefuseAVariableTheTableDoesNotList(t *testing.T) {
	t.Parallel()
	defer func() {
		if recovered := recover(); recovered == nil || !strings.Contains(recovered.(string), "DISPATCH_NOT_A_SETTING") {
			t.Fatalf("recovered %v, want a panic naming DISPATCH_NOT_A_SETTING", recovered)
		}
	}()
	envGetter(map[string]string{"DISPATCH_NOT_A_SETTING": "x"}).get("DISPATCH_NOT_A_SETTING")
}

func TestTheCloseSettingIsOffUnlessOn(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_CLOSE_PULL_REQUESTS"
	for _, row := range []struct {
		label string
		env   map[string]string
	}{
		{label: "unset"},
		{label: "on", env: map[string]string{name: "on"}},
		{label: "empty but set", env: map[string]string{name: ""}},
		{label: "off", env: map[string]string{name: "off"}},
		{label: "true", env: map[string]string{name: "true"}},
		{label: "1", env: map[string]string{name: "1"}},
		{label: "uppercase", env: map[string]string{name: "ON"}},
		{label: "padded", env: map[string]string{name: " on "}},
	} {
		t.Run(row.label, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(row.env))
			if value, set := row.env[name]; set && value != "on" {
				if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "unset") || !strings.Contains(err.Error(), `"on"`) {
					t.Fatalf("resolveBootConfig with %s=%q: got %v, want a refusal naming the setting and both allowed states", name, value, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			closer := boot.pullRequestCloser(nil, nil, nil, nil, nil)
			if _, on := row.env[name]; on {
				if concrete, ok := closer.(*prclose.Closer); !ok || concrete == nil {
					t.Fatalf("%s=on wired %T (%v), want a non-nil *prclose.Closer", name, closer, closer)
				}
			} else if closer != nil {
				t.Fatalf("%s unset wired %T, want no closer", name, closer)
			}
		})
	}
}

// bootEnvironment is an environment resolveBootConfig accepts, with overrides applied; an override
// of "" leaves the variable empty. It is a production cookie server: signInEnvironment's.
func bootEnvironment(overrides map[string]string) settingValues {
	return envGetter(signInEnvironment(overrides))
}

func rumFixtureSettings() map[string]string {
	return map[string]string{
		"DISPATCH_RUM_APPLICATION_ID": rand.Text(),
		"DISPATCH_RUM_CLIENT_TOKEN":   rand.Text(),
		"DISPATCH_RUM_SITE":           "us3.datadoghq.com",
		"DISPATCH_RUM_ENV":            "fixture-" + rand.Text(),
	}
}

func rumSettingReachesShell(setting, field string) func(*testing.T) {
	return func(t *testing.T) {
		values := rumFixtureSettings()
		boot, err := resolveBootConfig(bootEnvironment(values))
		if err != nil {
			t.Fatal("boot refused a complete RUM configuration")
		}
		if got := rumShellConfig(t, boot); len(got) != 5 || got[field] != values[setting] || got["proxy"] != "/api/v2/rum/forward" {
			t.Errorf("%s did not reach the dashboard shell as %s with the same-origin forward", setting, field)
		}
		missing := withOverrides(values, map[string]string{setting: " "})
		assertRUMDisabled(t, bootEnvironment(missing), missing, []string{setting}, "")
	}
}

func rumSiteReachesIntake(t *testing.T) {
	rumSettingReachesShell("DISPATCH_RUM_SITE", "site")(t)
	for _, region := range []string{"us3", "uk1"} {
		values := rumFixtureSettings()
		values["DISPATCH_RUM_SITE"] = region + ".datadoghq.com"
		boot, err := resolveBootConfig(bootEnvironment(values))
		if err != nil || boot.RUM == nil || boot.RUM.IntakeOrigin.String() != "https://browser-intake-"+region+"-datadoghq.com" {
			t.Errorf("%s did not select its fixed HTTPS intake", region)
		}
	}
	unsupported := rumFixtureSettings()
	unsupported["DISPATCH_RUM_SITE"] = "datadog.example"
	assertRUMDisabled(t, bootEnvironment(unsupported), unsupported, nil, "DISPATCH_RUM_SITE")
	assertRUMDisabled(t, bootEnvironment(nil), nil, nil, "")
}

func rumTestOriginReachesOnlyTheForward(t *testing.T) {
	const origin = "http://127.0.0.1:7777"
	const setting = "DISPATCH_TEST_RUM_INTAKE_ORIGIN"
	values := rumFixtureSettings()
	values[setting] = origin + "/"
	values["DISPATCH_LISTEN_HOST"] = "127.0.0.1"
	for _, fixture := range []struct {
		name string
		env  settingValues
	}{
		{"trusted_header", envGetter(headerIdentityEnvironment(values))},
		{"dev_sign_in", devSignInEnvironment(values)},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			boot, err := resolveBootConfig(fixture.env)
			if err != nil || boot.RUM == nil || boot.RUM.IntakeOrigin.String() != origin {
				t.Fatal("the loopback test origin did not replace the intake origin")
			}
			got := rumShellConfig(t, boot)
			if len(got) != 5 || got["proxy"] != "/api/v2/rum/forward" {
				t.Fatal("the dashboard must still use the same-origin forward with a local intake")
			}
			for _, value := range got {
				if strings.Contains(value, origin) {
					t.Fatal("the loopback origin reached the browser configuration")
				}
			}
		})
	}
	assertRUMRefusal(t, bootEnvironment(values), values, setting)
	cookieWithoutOIDC := withOverrides(values, map[string]string{"DISPATCH_IDENTITY": "cookie"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(cookieWithoutOIDC)), cookieWithoutOIDC, setting)
	partial := withOverrides(values, map[string]string{
		"DISPATCH_RUM_APPLICATION_ID": "",
		"DISPATCH_RUM_CLIENT_TOKEN":   "",
		"DISPATCH_RUM_SITE":           "datadog.example",
	})
	assertRUMRefusal(t, bootEnvironment(partial), partial, setting)
	assertRUMDisabled(t, envGetter(headerIdentityEnvironment(partial)), partial,
		[]string{"DISPATCH_RUM_APPLICATION_ID", "DISPATCH_RUM_CLIENT_TOKEN"}, "DISPATCH_RUM_SITE")
	public := withOverrides(values, map[string]string{"DISPATCH_LISTEN_HOST": "0.0.0.0"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(public)), public, setting)
	if _, err := resolveBootConfig(devSignInEnvironment(public)); err == nil || !strings.Contains(err.Error(), "DISPATCH_LISTEN_HOST") {
		t.Fatal("dev sign-in with a RUM capture did not refuse a non-loopback listener")
	}
	configuredKey := withOverrides(values, map[string]string{"DISPATCH_SIGNING_KEY": "production-cookie-key"})
	assertRUMRefusal(t, devSignInEnvironment(configuredKey), values, "DISPATCH_SIGNING_KEY")
	wrongPartial := withOverrides(partial, map[string]string{setting: origin + "/capture"})
	assertRUMRefusal(t, envGetter(headerIdentityEnvironment(wrongPartial)), wrongPartial, setting)
	for _, invalid := range []string{
		"http://example.net:7777",
		"https://127.0.0.1:7777",
		"http://user:password@127.0.0.1:7777",
		"http://127.0.0.1:7777/capture",
		"http://127.0.0.1:7777/%2F",
		"http://127.0.0.1:7777?",
		"http://127.0.0.1:7777?query",
		"http://127.0.0.1:7777#",
		"http://127.0.0.1:7777#fragment",
		"\t",
	} {
		wrong := withOverrides(values, map[string]string{setting: invalid})
		assertRUMRefusal(t, envGetter(headerIdentityEnvironment(wrong)), wrong, setting)
		assertRUMRefusal(t, devSignInEnvironment(wrong), wrong, setting)
	}
}

func assertRUMDisabled(t *testing.T, env settingValues, values map[string]string, missing []string, unsupported string) {
	t.Helper()
	var logged cmdtest.LockedBuffer
	restore := logtest.Swap(t, slog.NewJSONHandler(&logged, nil))
	boot, err := resolveBootConfig(env)
	restore()
	if err != nil || boot.RUM != nil {
		t.Fatal("boot must accept the settings with no RUM configuration")
	}
	if rumShell(t, boot) != rumShellHTML {
		t.Error("the dashboard must serve the original shell with RUM disabled")
	}
	output := logged.String()
	for name, value := range values {
		if value := strings.TrimSpace(value); value != "" && strings.Contains(output, value) {
			t.Errorf("startup warning exposed the value of %s", name)
		}
	}
	lines := logtest.JSONLines(t, output)
	if len(missing) == 0 && unsupported == "" {
		if len(lines) != 0 {
			t.Error("boot logged a warning with no RUM settings or override")
		}
		return
	}
	if len(lines) != 1 || lines[0][slog.LevelKey] != slog.LevelWarn.String() {
		t.Fatalf("boot logged %d lines, want one warning", len(lines))
	}
	if got, _ := lines[0]["missing"].(string); got != strings.Join(missing, ", ") {
		t.Errorf("the warning did not list exactly these missing settings: %v", missing)
	}
	if got, _ := lines[0]["unsupported"].(string); got != unsupported {
		t.Errorf("the warning did not identify the unsupported setting %q", unsupported)
	}
}

func assertRUMRefusal(t *testing.T, env settingValues, values map[string]string, setting string) {
	t.Helper()
	_, err := resolveBootConfig(env)
	if err == nil || !strings.Contains(err.Error(), setting) {
		t.Fatalf("boot did not refuse the RUM configuration by naming %s", setting)
	}
	for name, value := range values {
		if value := strings.TrimSpace(value); value != "" && strings.Contains(err.Error(), value) {
			t.Errorf("boot refusal exposed the value of %s", name)
		}
	}
}

const rumShellHTML = "<!doctype html><html><head></head><body></body></html>"

func rumShell(t *testing.T, boot bootConfig) string {
	t.Helper()
	path := writeFile(t, "index.html", rumShellHTML)
	options := routes.AppContextOptions{WebDistDir: filepath.Dir(path)}
	url := "/"
	if boot.DevSignIn {
		options.ServerURL = devSignInOrigin
		url = devSignInOrigin + "/"
	}
	handler := routerFor(t, boot, options)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, url, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("dashboard shell status = %d, want 200", response.Code)
	}
	return response.Body.String()
}

func rumShellConfig(t *testing.T, boot bootConfig) map[string]string {
	t.Helper()
	_, after, open := strings.Cut(rumShell(t, boot), `<script id="dispatch-rum-config" type="application/json">`)
	data, _, close := strings.Cut(after, "</script>")
	var config map[string]string
	if !open || !close || json.Unmarshal([]byte(data), &config) != nil {
		t.Fatal("dashboard shell did not hold an inert RUM configuration")
	}
	return config
}

// listenerBearers serves GET /api/v1/agents with Dispatch resolved from overrides against a listener
// stand-in that answers 401 to every bearer but taken, and returns every Authorization it received.
func listenerBearers(t *testing.T, overrides map[string]string, taken string) []string {
	t.Helper()
	authorizations := make(chan string, 8)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorizations <- r.Header.Get("Authorization")
		if r.Header.Get("Authorization") != taken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer listener.Close()
	overrides["ENVOY_URL"] = listener.URL
	request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice")
	response := httptest.NewRecorder()
	routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: %d %s", response.Code, response.Body.String())
	}
	close(authorizations)
	var got []string
	for authorization := range authorizations {
		got = append(got, authorization)
	}
	return got
}

func resolveWith(t *testing.T, overrides map[string]string) bootConfig {
	t.Helper()
	boot, err := resolveBootConfig(bootEnvironment(overrides))
	if err != nil {
		t.Fatalf("resolveBootConfig(%v): %v", overrides, err)
	}
	return boot
}

func refusedWith(t *testing.T, overrides map[string]string, naming string) {
	t.Helper()
	if _, err := resolveBootConfig(bootEnvironment(overrides)); err == nil || !strings.Contains(err.Error(), naming) {
		t.Errorf("resolveBootConfig(%v): err = %v, want a refusal naming %s", overrides, err, naming)
	}
}

// writeFile writes contents under a test directory and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// envoyJSONHome is a home directory whose user envoy.json names a dashboard origin and NATS
// servers, for the settings that override it.
func envoyJSONHome(t *testing.T) string {
	t.Helper()
	path := writeFile(t, filepath.Join(".config", "legion", "envoy.json"),
		`{"envoy": {"natsUrls": ["nats://from-envoy-json:4222"]}, "dispatch": {"serverUrl": "https://from-envoy-json.example"}}`)
	return filepath.Dir(filepath.Dir(filepath.Dir(path)))
}

// routerFor is the router main serves for boot, built through appContextOptions as main builds it.
// built is what main makes from the rest of the configuration, holding what a case's requests reach
// (the GitHub App, the store, the dashboard origin) and nil elsewhere.
func routerFor(t *testing.T, boot bootConfig, built routes.AppContextOptions) http.Handler {
	t.Helper()
	built.Lifetime = t.Context()
	appCtx, err := appContextFor(t, boot, built)
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler, background := routes.New(appCtx)
	t.Cleanup(func() {
		testwait.Returns(t, "the router's background work (api.Background.Wait: detached work, sockets, hub, relay, mention sender) to end once the test's lifetime ended", background.Wait)
	})
	return handler
}

// testSigningKey is the one-key set appContextFor gives the router.
var testSigningKey = auth.SingleSigningKey("signing-key")

// appContextFor is routes.BuildAppContext as main calls it, with the signing key, the session store
// and the request identity main builds for boot (requestIdentityFor) filled in, so a request
// carrying signedIn's cookie is that person's. built.People is a store with no database unless the
// case's requests record people (dev sign-in, a pool sign-in, header identity). A case that gives no
// document service (built.Docs) gets one over the router's store, event broker, identity and
// server URL, which is shut down once t ends.
func appContextFor(t testing.TB, boot bootConfig, built routes.AppContextOptions) (*routes.AppContext, error) {
	t.Helper()
	built.SigningKey = testSigningKey
	if built.People == nil {
		built.People = store.NewPgPeopleStore(nil, built.SigningKey, nil)
	}
	built.Sessions = currentSessions{}
	built.Identity = requestIdentityFor(boot, built.SigningKey, built.People, built.Sessions, built.SignIn)
	options := appContextOptions(boot, built)
	if options.Docs == nil {
		if options.Events == nil {
			options.Events = events.NewBroker()
		}
		origins := documentDeps(boot, options.ServerURL, docs.Deps{}).Origins
		documents := docs.New(docs.Deps{Store: options.Store, Events: options.Events, Identity: options.Identity, Origins: origins})
		t.Cleanup(func() {
			if err := documents.Shutdown(context.Background()); err != nil {
				t.Errorf("shut the document service down: %v", err)
			}
		})
		options.Docs = documents
	}
	return routes.BuildAppContext(options)
}

// testPeople is a people store over a fresh test database, with the pool it writes through, so a
// test can date a confirmation back in SQL (ageConfirmation): the store dates every confirmation
// by the database's clock.
type testPeople struct {
	*store.PgPeopleStore
	pool *store.Pool
}

// peopleStore is a people store over a fresh test database, for a case whose requests record people,
// sealing refresh tokens under the signing key appContextFor gives the router, as main does.
func peopleStore(t *testing.T) testPeople {
	t.Helper()
	pool := storetest.Open(t).Pool
	return testPeople{PgPeopleStore: store.NewPgPeopleStore(pool, testSigningKey, nil), pool: pool}
}

// currentSessions is a session store holding every login's session at generation 0, as a fresh
// database holds it after the login's first sign-in.
type currentSessions struct{}

func (currentSessions) EnsureSession(context.Context, string) (int64, error) { return 0, nil }

func (currentSessions) CurrentSessionGeneration(context.Context, string) (int64, bool, error) {
	return 0, true, nil
}

func (currentSessions) RevokeSessions(context.Context, string) error { return nil }

// signedIn adds to request the session cookie a sign-in as login sets.
func signedIn(t *testing.T, request *http.Request, login string) *http.Request {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, 0, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(cookie)
	return request
}

// devSignIn answers GET /auth/_dev/signin?login=<login> as a browser on this machine sends it to
// the dashboard origin, from the router main serves for boot.
func devSignIn(t *testing.T, boot bootConfig, login string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, devSignInOrigin+"/auth/_dev/signin?login="+url.QueryEscape(login), nil)
	request.RemoteAddr = "127.0.0.1:40000"
	response := httptest.NewRecorder()
	routerFor(t, boot, routes.AppContextOptions{ServerURL: devSignInOrigin, People: peopleStore(t)}).ServeHTTP(response, request)
	return response
}

// signInPool is a sign-in pool on this machine with Dispatch's app client, clientID and
// clientSecret, the one DISPATCH_SIGNIN_ISSUER names in a case, registering the callback the
// router signInRouter builds names for the Host startSignIn's request carries, dispatch.test.
func signInPool(t *testing.T, clientID, clientSecret string) *oidctest.Issuer {
	t.Helper()
	pool := oidctest.New(t)
	pool.EnableCodeFlow(pool.PublishKey(t, "signing-key"), clientID, clientSecret, "http://dispatch.test/auth/callback")
	return pool
}

// signInRouter is the router main serves for boot over people, with the sign-in pool's code flow
// main builds from boot's DISPATCH_SIGNIN_* settings (signInFlow), and a store of its own, whose
// event log's head GET /auth/whoami answers.
func signInRouter(t *testing.T, boot bootConfig, people auth.PeopleStore) http.Handler {
	t.Helper()
	flow := signInFlow(boot)
	if flow == nil {
		t.Fatalf("boot configures no sign-in pool: %+v", boot)
	}
	return routerFor(t, boot, routes.AppContextOptions{SignIn: flow, People: people, Store: storetest.Open(t)})
}

// startSignIn answers GET /auth/start from handler: the redirect to the pool's authorization
// endpoint, with the state cookie.
func startSignIn(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/start", nil))
	if response.Code != http.StatusFound {
		t.Fatalf("GET /auth/start: %d %s, want a redirect to the sign-in pool", response.Code, response.Body.String())
	}
	return response
}

// poolSignIn runs a whole sign-in through handler, a router signInRouter built, against pool: start,
// the pool's sign-in as a person the federated provider names alice@example.com in groups, and the
// callback, whose answer it returns.
func poolSignIn(t *testing.T, handler http.Handler, pool *oidctest.Issuer, groups ...string) *httptest.ResponseRecorder {
	t.Helper()
	return codeFlowSignIn(t, handler, pool, map[string]any{
		"sub":              "person-subject",
		"cognito:username": "ExampleIdP_alice@example.com",
		"cognito:groups":   groups,
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	})
}

// googleSignIn runs a whole sign-in through handler against issuer standing in for Google, as a
// verified account alice@example.com whose Workspace domain is hd.
func googleSignIn(t *testing.T, handler http.Handler, issuer *oidctest.Issuer, hd string) *httptest.ResponseRecorder {
	t.Helper()
	return codeFlowSignIn(t, handler, issuer, map[string]any{
		"sub":            "google-subject",
		"email":          "alice@example.com",
		"email_verified": true,
		"hd":             hd,
	})
}

// codeFlowSignIn runs a whole sign-in through handler against issuer as the person claims names:
// start, the issuer's sign-in, and the callback, whose answer it returns.
func codeFlowSignIn(t *testing.T, handler http.Handler, issuer *oidctest.Issuer, claims map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	issuer.SignInAs(claims)
	start := startSignIn(t, handler)
	code, state := issuer.Authorize(t, start.Header().Get("Location"))
	callback := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(state), nil)
	for _, cookie := range start.Result().Cookies() {
		callback.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, callback)
	return response
}

// whoamiAfter answers GET /auth/whoami from handler carrying the session cookie signIn set.
func whoamiAfter(handler http.Handler, signIn *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
	for _, cookie := range signIn.Result().Cookies() {
		if cookie.Name == "dsession" {
			request.AddCookie(cookie)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// ageConfirmation dates email's last confirmation two hours back by the database's clock, so their
// next request finds it older than the hour.
func ageConfirmation(t *testing.T, people testPeople, email string) {
	t.Helper()
	membership, found, err := people.Membership(context.Background(), email)
	if err != nil || !found || membership.RefreshToken == "" {
		t.Fatalf("the membership of %s: %+v, found %t, %v; want a refresh token", email, membership, found, err)
	}
	if _, err := people.pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, email); err != nil {
		t.Fatal(err)
	}
}

// sessionCookieSet reports whether response set Dispatch's session cookie.
func sessionCookieSet(response *httptest.ResponseRecorder) bool {
	return slices.ContainsFunc(response.Result().Cookies(), func(cookie *http.Cookie) bool { return cookie.Name == "dsession" && cookie.Value != "" })
}

// errorCode is the code of a JSON error response.
func errorCode(response *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return body.Code
}

// natsConnect connects to url with the environment values holds, read through the settings table
// alone (bus.WithEnvironment), and closes the client when the connect succeeds: a case reads only
// its error.
func natsConnect(values map[string]string, url string) error {
	client, err := bus.Connect([]string{url}, bus.WithEnvironment(envGetter(values).lookup))
	if err == nil {
		client.Close()
	}
	return err
}

// localNATS is a NATS URL nothing listens on. Each of TestEverySettingReachesItsReader's cases
// that connects to it fails before it dials, on the setting it names;
// TestTheNATSSOCKS5ProxyCarriesTheConnect hands it to a proxy that refuses the connect.
const localNATS = "nats://127.0.0.1:1"

// Every setting reaches its reader through the table, as it resolved before the table existed:
// each case hands its variable to the reader main hands it to, through the settings read alone,
// never the process environment, so a reader that reads around the table fails its case.
func TestEverySettingReachesItsReader(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault); and it sets
	// environment variables for the whole process.
	appJSON := func(t *testing.T) string {
		return filepath.Dir(writeFile(t, "app.json", `{"clientId":"Iv1.file"}`))
	}
	loadApp := func(t *testing.T, values map[string]string) (string, string, error) {
		t.Helper()
		app, source, err := loadAppCredentials(envGetter(values), appJSON(t))
		if err != nil {
			return "", "", err
		}
		return app.ClientID, source.String(), nil
	}
	envoyJSON := func(t *testing.T, values map[string]string) (*config.EnvoyConfig, error) {
		t.Helper()
		return loadEnvoyConfig(envGetter(values), config.LoadOptions{CWD: t.TempDir(), HomeDir: envoyJSONHome(t)})
	}
	// brokerReceived is the call the secrets broker DISPATCH_AGENT_SECRETS_URL names receives, as
	// "<method> <request URI> <Authorization>", when a signed-in human lists the credential
	// requests awaiting them, with token in the file DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE
	// names.
	brokerReceived := func(t *testing.T, token string) string {
		t.Helper()
		received := make(chan string, 1)
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			received <- r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"requests":[]}`))
		}))
		defer broker.Close()
		boot := resolveWith(t, map[string]string{
			"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", token),
		})
		request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/credential-requests?approver=me", nil), "alice")
		response := httptest.NewRecorder()
		routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/credential-requests: %d %s", response.Code, response.Body.String())
		}
		select {
		case got := <-received:
			return got
		default:
			t.Fatal("GET /api/v1/credential-requests answered without calling the broker")
			return ""
		}
	}

	cases := map[string]func(t *testing.T){
		"DISPATCH_MERGE_WINDOW_REPOS":      TestMergeWindowRepositoriesSetting,
		"DISPATCH_MERGE_WINDOW_WORKER_URL": TestMergeWindowWorkerURLSetting,
		"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": TestMergeWindowQueueCapsSetting,
		"DISPATCH_CLOSE_PULL_REQUESTS":     TestTheCloseSettingIsOffUnlessOn,
		"DATABASE_URL": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DATABASE_URL": " postgres://from-the-table "}); boot.DatabaseURL != "postgres://from-the-table" {
				t.Errorf("DatabaseURL = %q", boot.DatabaseURL)
			}
			refusedWith(t, map[string]string{"DATABASE_URL": ""}, "DATABASE_URL")
			var stdout, stderr bytes.Buffer
			unreachable := map[string]string{"DATABASE_URL": "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"}
			if code := runSubcommand(context.Background(), []string{"census"}, envGetter(unreachable), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "census: connect") {
				t.Errorf("census with an unreachable DATABASE_URL: exit %d, stderr %q, want a connect failure", code, stderr.String())
			}
		},
		"DISPATCH_AGENT_TOKEN": func(t *testing.T) {
			refusedWith(t, map[string]string{"DISPATCH_AGENT_TOKEN": ""}, "DISPATCH_AGENT_TOKEN required")
			refusedWith(t, map[string]string{"DISPATCH_AGENT_TOKEN": " \n "}, "DISPATCH_AGENT_TOKEN required")
			// A refusal names the entry by its position and never by its value: the boot log
			// carries it.
			for setting, naming := range map[string]string{
				"new-token  old-token":          "DISPATCH_AGENT_TOKEN entry 2 of 3 is empty",
				"new-token\r\nold-token":        "DISPATCH_AGENT_TOKEN entry 2 of 3 is empty",
				"new-token old-token new-token": "DISPATCH_AGENT_TOKEN entry 3 of 3 repeats entry 1",
			} {
				_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_AGENT_TOKEN": setting}))
				if err == nil || !strings.Contains(err.Error(), naming) || strings.Contains(err.Error(), "new-token") || strings.Contains(err.Error(), "old-token") {
					t.Errorf("DISPATCH_AGENT_TOKEN=%q: err = %v, want a refusal naming %q and no value", setting, err, naming)
				}
			}
			// One value is the shared token as it always was, the whitespace around it trimmed:
			// the router takes that bearer as the shared token, and looks any other up as a
			// personal token, which the store does not hold.
			t.Run("one value", func(t *testing.T) {
				handler := routerFor(t, resolveWith(t, map[string]string{"DISPATCH_AGENT_TOKEN": " table-token "}), routes.AppContextOptions{Store: storetest.Open(t)})
				if response := whoamiAs(handler, "table-token", ""); !answersSharedToken(response) {
					t.Errorf("DISPATCH_AGENT_TOKEN=' table-token ': GET /api/v1/whoami with table-token answered %d %s, want 200 naming the shared token (an agent with no owner)", response.Code, response.Body.String())
				}
				if response := whoamiAs(handler, "other-token", ""); response.Code != http.StatusUnauthorized {
					t.Errorf("DISPATCH_AGENT_TOKEN=' table-token ': GET /api/v1/whoami with other-token answered %d %s, want 401", response.Code, response.Body.String())
				}
			})
			t.Run("several values", sharedAgentTokenListReachesTheAPI)
		},
		"DISPATCH_IDENTITY": func(t *testing.T) {
			header, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY": " header:X-Dispatch-User "})))
			if err != nil || header.IdentityHeader != "X-Dispatch-User" {
				t.Errorf("header: IdentityHeader = %q, %v", header.IdentityHeader, err)
			}
			if boot := resolveWith(t, nil); boot.IdentityHeader != "" {
				t.Errorf("unset: IdentityHeader = %q, want cookie identity", boot.IdentityHeader)
			}
			refusedWith(t, map[string]string{"DISPATCH_IDENTITY": "basic"}, "DISPATCH_IDENTITY")
			if iap, err := resolveBootConfig(envGetter(iapIdentityEnvironment(nil))); err != nil || iap.IAPAudience != testIAPAudience {
				t.Errorf("iap: IAPAudience = %q, %v", iap.IAPAudience, err)
			}
			// The identity main builds for the router: a header server names the person the
			// header names, lowercased, and records them.
			t.Run("router", func(t *testing.T) {
				request := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
				request.Header.Set("X-Dispatch-User", "Alice@Example.com")
				response := httptest.NewRecorder()
				routerFor(t, header, routes.AppContextOptions{People: peopleStore(t), Store: storetest.Open(t)}).ServeHTTP(response, request)
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"login":"alice@example.com"`) {
					t.Errorf("DISPATCH_IDENTITY=header:X-Dispatch-User: GET /auth/whoami answered %d %s, want alice@example.com", response.Code, response.Body.String())
				}
			})
			// An IAP server names the person of a verified assertion IAP signed for its audience,
			// lowercased, admits only an account of DISPATCH_SIGNIN_DOMAIN, records the member,
			// and never takes IAP's unsigned email header for a person.
			t.Run("iap router", func(t *testing.T) {
				keys, signing := iapKeySet(t)
				people := peopleStore(t)
				handler := routerFor(t, iapBoot(t, keys, nil), routes.AppContextOptions{People: people, Store: storetest.Open(t)})
				member := iapWhoami(handler, iapAssertion(t, keys, signing, testIAPAudience, "example.com"), nil)
				if member.Code != http.StatusOK || !strings.Contains(member.Body.String(), `"login":"a.person@example.com"`) {
					t.Errorf("DISPATCH_IDENTITY=iap: a member's assertion: GET /auth/whoami answered %d %s, want a.person@example.com", member.Code, member.Body.String())
				}
				if _, found, err := people.Membership(context.Background(), "a.person@example.com"); err != nil || !found {
					t.Errorf("DISPATCH_IDENTITY=iap: the member was not recorded: found %t, %v", found, err)
				}
				for name, response := range map[string]*httptest.ResponseRecorder{
					"an account of another domain": iapWhoami(handler, iapAssertion(t, keys, signing, testIAPAudience, "other.example"), nil),
					"a forged assertion":           iapWhoami(handler, iapAssertion(t, keys, oidctest.NewES256Key(t, signing.KeyID()), testIAPAudience, "example.com"), nil),
					"IAP's unsigned email header":  iapWhoami(handler, "", map[string]string{"X-Goog-Authenticated-User-Email": "accounts.google.com:a.person@example.com"}),
				} {
					if response.Code != http.StatusUnauthorized {
						t.Errorf("DISPATCH_IDENTITY=iap: %s: GET /auth/whoami answered %d %s, want 401", name, response.Code, response.Body.String())
					}
				}
			})
		},
		"DISPATCH_IAP_AUDIENCE": func(t *testing.T) {
			iap, err := resolveBootConfig(envGetter(iapIdentityEnvironment(map[string]string{"DISPATCH_IAP_AUDIENCE": " " + testIAPAudience + " "})))
			if err != nil || iap.IAPAudience != testIAPAudience {
				t.Errorf("IAPAudience = %q, %v", iap.IAPAudience, err)
			}
			refusedWith(t, map[string]string{"DISPATCH_IAP_AUDIENCE": testIAPAudience}, "DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap")
			// The audience the router's identity holds each assertion to: one IAP signed for
			// another backend service is refused, the same assertion for this one admitted.
			t.Run("router", func(t *testing.T) {
				keys, signing := iapKeySet(t)
				handler := routerFor(t, iapBoot(t, keys, nil), routes.AppContextOptions{People: peopleStore(t), Store: storetest.Open(t)})
				if response := iapWhoami(handler, iapAssertion(t, keys, signing, "/projects/123456789012/global/backendServices/1", "example.com"), nil); response.Code != http.StatusUnauthorized {
					t.Errorf("an assertion for another audience: GET /auth/whoami answered %d %s, want 401", response.Code, response.Body.String())
				}
				if response := iapWhoami(handler, iapAssertion(t, keys, signing, testIAPAudience, "example.com"), nil); response.Code != http.StatusOK {
					t.Errorf("the same assertion for DISPATCH_IAP_AUDIENCE: GET /auth/whoami answered %d %s, want 200", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_SIGNIN_ISSUER": func(t *testing.T) {
			pool := signInPool(t, "dispatch-client", "client-secret")
			boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": " " + pool.URL() + " "})
			if boot.SignInIssuer != pool.URL() {
				t.Errorf("SignInIssuer = %q", boot.SignInIssuer)
			}
			refusedWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": ""}, "DISPATCH_SIGNIN_ISSUER missing")
			// The pool main builds the code flow for: /auth/start sends the browser to its
			// authorization endpoint. A pool whose discovery fails does not stop the router being
			// built: /auth/start answers 503 SIGNIN_UNAVAILABLE until the pool answers.
			t.Run("router", func(t *testing.T) {
				if location := startSignIn(t, signInRouter(t, boot, peopleStore(t))).Header().Get("Location"); !strings.HasPrefix(location, pool.URL()+"/") {
					t.Errorf("DISPATCH_SIGNIN_ISSUER=%s: GET /auth/start redirected to %q, want the pool's authorization endpoint", pool.URL(), location)
				}
				pool.FailDiscovery(http.StatusServiceUnavailable)
				response := httptest.NewRecorder()
				signInRouter(t, boot, peopleStore(t)).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/start", nil))
				if response.Code != http.StatusServiceUnavailable || errorCode(response) != "SIGNIN_UNAVAILABLE" {
					t.Errorf("a pool whose discovery fails: GET /auth/start answered %d %s, want 503 SIGNIN_UNAVAILABLE", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_SIGNIN_CLIENT_ID": func(t *testing.T) {
			pool := signInPool(t, "table-client", "client-secret")
			boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_CLIENT_ID": " table-client "})
			if boot.SignInClientID != "table-client" {
				t.Errorf("SignInClientID = %q", boot.SignInClientID)
			}
			refusedWith(t, map[string]string{"DISPATCH_SIGNIN_CLIENT_ID": ""}, "DISPATCH_SIGNIN_CLIENT_ID missing")
			// The client the router's sign-in names to the pool.
			t.Run("router", func(t *testing.T) {
				location, err := url.Parse(startSignIn(t, signInRouter(t, boot, peopleStore(t))).Header().Get("Location"))
				if err != nil || location.Query().Get("client_id") != "table-client" {
					t.Errorf("DISPATCH_SIGNIN_CLIENT_ID=table-client: GET /auth/start redirected to %v (%v), want client_id table-client", location, err)
				}
			})
		},
		"DISPATCH_SIGNIN_CLIENT_SECRET": func(t *testing.T) {
			pool := signInPool(t, "dispatch-client", "table-secret")
			boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_CLIENT_SECRET": " table-secret "})
			if boot.SignInClientSecret != "table-secret" {
				t.Errorf("SignInClientSecret = %q", boot.SignInClientSecret)
			}
			refusedWith(t, map[string]string{"DISPATCH_SIGNIN_CLIENT_SECRET": ""}, "DISPATCH_SIGNIN_CLIENT_SECRET missing")
			// The secret the router's code exchange authenticates with: the pool refuses any other.
			t.Run("router", func(t *testing.T) {
				if response := poolSignIn(t, signInRouter(t, boot, peopleStore(t)), pool, "dispatch-members"); response.Code != http.StatusFound || !sessionCookieSet(response) {
					t.Errorf("DISPATCH_SIGNIN_CLIENT_SECRET=table-secret: the callback answered %d %s, want a signed-in redirect", response.Code, response.Body.String())
				}
				wrong := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_CLIENT_SECRET": "another-secret"})
				if response := poolSignIn(t, signInRouter(t, wrong, peopleStore(t)), pool, "dispatch-members"); response.Code != http.StatusBadGateway || sessionCookieSet(response) {
					t.Errorf("a secret the pool does not hold: the callback answered %d %s, want 502 and no session", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_SIGNIN_GROUP": func(t *testing.T) {
			pool := signInPool(t, "dispatch-client", "client-secret")
			boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_GROUP": " table-group "})
			if boot.SignInGroup != "table-group" {
				t.Errorf("SignInGroup = %q", boot.SignInGroup)
			}
			refusedWith(t, map[string]string{"DISPATCH_SIGNIN_GROUP": ""}, "DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN missing")
			// The group the router's sign-in admits: a member signs in, anyone else is refused. Past
			// the hour, the membership check main attaches to cookie identity renews the member's
			// sign-in with the pool against the same group, and signs out a person the pool no
			// longer puts in it.
			t.Run("router", func(t *testing.T) {
				people := peopleStore(t)
				handler := signInRouter(t, boot, people)
				member := poolSignIn(t, handler, pool, "other-group", "table-group")
				if member.Code != http.StatusFound || !sessionCookieSet(member) {
					t.Fatalf("a member of table-group: the callback answered %d %s, want a signed-in redirect", member.Code, member.Body.String())
				}
				if response := poolSignIn(t, handler, pool, "dispatch-members"); response.Code != http.StatusForbidden || sessionCookieSet(response) {
					t.Errorf("a person outside table-group: the callback answered %d %s, want 403 and no session", response.Code, response.Body.String())
				}
				ageConfirmation(t, people, "alice@example.com")
				if response := whoamiAfter(handler, member); response.Code != http.StatusOK || pool.Refreshes() != 1 {
					t.Errorf("a member of table-group past the hour: whoami answered %d %s after %d refreshes, want 200 after one refresh", response.Code, response.Body.String(), pool.Refreshes())
				}
				ageConfirmation(t, people, "alice@example.com")
				pool.UpdateGrants(func(claims map[string]any) { claims["cognito:groups"] = []string{"other-group"} })
				if response := whoamiAfter(handler, member); response.Code != http.StatusUnauthorized {
					t.Errorf("a member the pool dropped from table-group, past the hour: whoami answered %d %s, want 401", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_SIGNIN_DOMAIN": func(t *testing.T) {
			google := map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com", "DISPATCH_SIGNIN_GROUP": ""}
			domain := func(value string) map[string]string {
				overrides := map[string]string{"DISPATCH_SIGNIN_DOMAIN": value}
				for name, value := range google {
					overrides[name] = value
				}
				return overrides
			}
			boot := resolveWith(t, domain(" example.com "))
			if boot.SignInDomain != "example.com" || boot.SignInGroup != "" {
				t.Errorf("SignInDomain = %q, SignInGroup = %q", boot.SignInDomain, boot.SignInGroup)
			}
			refusedWith(t, domain("Example.com"), "DISPATCH_SIGNIN_DOMAIN must be a lowercase domain name such as example.com; got a value of 11 characters")
			refusedWith(t, map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}, "DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set")
			// The domain the code flow main discovers names to Google and the router's sign-in
			// admits, against a fake issuer in Google's place so no test calls Google: the domain
			// resolved under Google's issuer. An account of the domain signs in, anyone else is
			// refused, and past the hour the membership check main attaches to cookie identity
			// renews the member's sign-in against the same domain, and signs out an account that
			// left it.
			pool := signInPool(t, "dispatch-client", "client-secret")
			boot.SignInIssuer = pool.URL()
			t.Run("router", func(t *testing.T) {
				people := peopleStore(t)
				handler := signInRouter(t, boot, people)
				location, err := url.Parse(startSignIn(t, handler).Header().Get("Location"))
				if err != nil || location.Query().Get("hd") != "example.com" || location.Query().Get("access_type") != "offline" {
					t.Errorf("DISPATCH_SIGNIN_DOMAIN=example.com: GET /auth/start redirected to %v (%v), want hd example.com with offline access", location, err)
				}
				member := googleSignIn(t, handler, pool, "example.com")
				if member.Code != http.StatusFound || !sessionCookieSet(member) {
					t.Fatalf("an account of example.com: the callback answered %d %s, want a signed-in redirect", member.Code, member.Body.String())
				}
				if response := googleSignIn(t, handler, pool, "other.example"); response.Code != http.StatusForbidden || sessionCookieSet(response) {
					t.Errorf("an account of other.example: the callback answered %d %s, want 403 and no session", response.Code, response.Body.String())
				}
				ageConfirmation(t, people, "alice@example.com")
				if response := whoamiAfter(handler, member); response.Code != http.StatusOK || pool.Refreshes() != 1 {
					t.Errorf("an account of example.com past the hour: whoami answered %d %s after %d refreshes, want 200 after one refresh", response.Code, response.Body.String(), pool.Refreshes())
				}
				ageConfirmation(t, people, "alice@example.com")
				pool.UpdateGrants(func(claims map[string]any) { claims["hd"] = "other.example" })
				if response := whoamiAfter(handler, member); response.Code != http.StatusUnauthorized {
					t.Errorf("an account that left example.com, past the hour: whoami answered %d %s, want 401", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_IDENTITY_HEADER_TRUSTED": func(t *testing.T) {
			for _, value := range []string{"", "true"} {
				if _, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY_HEADER_TRUSTED": value}))); err == nil || !strings.Contains(err.Error(), "DISPATCH_IDENTITY_HEADER_TRUSTED=1") {
					t.Errorf("header identity with DISPATCH_IDENTITY_HEADER_TRUSTED=%q: err = %v, want a refusal naming it", value, err)
				}
			}
			if _, err := resolveBootConfig(envGetter(headerIdentityEnvironment(nil))); err != nil {
				t.Errorf("header identity with DISPATCH_IDENTITY_HEADER_TRUSTED=1: %v", err)
			}
		},
		"DISPATCH_LISTEN_HOST": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_LISTEN_HOST": "[::1]"}); boot.ListenAddr != "[::1]:8766" {
				t.Errorf("ListenAddr = %q", boot.ListenAddr)
			}
			if boot := resolveWith(t, nil); boot.ListenAddr != ":8766" {
				t.Errorf("unset: ListenAddr = %q, want every interface", boot.ListenAddr)
			}
		},
		"DISPATCH_PORT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_PORT": "9123"}); boot.ListenAddr != ":9123" {
				t.Errorf("ListenAddr = %q", boot.ListenAddr)
			}
			refusedWith(t, map[string]string{"DISPATCH_PORT": "0"}, "DISPATCH_PORT")
		},
		"DISPATCH_LISTEN_FD": func(t *testing.T) {
			descriptor, address := listeningFD(t, "tcp4", "127.0.0.1:0")
			port := strconv.Itoa(address.Port)
			// Unset, the server binds the address the other two settings build.
			if boot := resolveWith(t, nil); boot.ListenSocket != nil {
				t.Errorf("unset: ListenSocket = %v, want none", boot.ListenSocket)
			}
			// Set, the server serves on the socket at its own address, with neither other setting
			// set, with both naming that address, or with both empty, which is unset: an empty
			// DISPATCH_LISTEN_HOST does not ask for every interface of a socket on one address.
			for _, overrides := range []map[string]string{
				{"DISPATCH_LISTEN_FD": descriptor},
				{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": port},
				{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": " [127.0.0.1] ", "DISPATCH_PORT": " " + port + " "},
				{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": "", "DISPATCH_PORT": ""},
				{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": " ", "DISPATCH_PORT": " "},
			} {
				boot := resolveWith(t, overrides)
				if boot.ListenSocket == nil || boot.ListenAddr != address.String() || boot.ListenSocket.Addr().String() != address.String() {
					t.Errorf("%v: ListenAddr = %q, ListenSocket = %v; want the socket on %s", overrides, boot.ListenAddr, boot.ListenSocket, address)
				}
			}
			// A setting that names another address than the socket's is refused, naming the
			// setting and the socket; so is port 0, which never names a socket's port.
			otherPort := strconv.Itoa(address.Port%65535 + 1)
			for name, value := range map[string]string{
				"DISPATCH_PORT":        otherPort,
				"DISPATCH_LISTEN_HOST": "127.0.0.2",
			} {
				_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_LISTEN_FD": descriptor, name: value}))
				if err == nil || !strings.Contains(err.Error(), name+"="+value) || !strings.Contains(err.Error(), "DISPATCH_LISTEN_FD="+descriptor) {
					t.Errorf("%s=%s with the socket on %s: err = %v, want a refusal naming both", name, value, address, err)
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_PORT": "0"}, "DISPATCH_PORT=0")
			// A descriptor that is not a listening socket is refused, and nothing is bound in its
			// place.
			notASocket, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer notASocket.Close()
			refusedWith(t, map[string]string{"DISPATCH_LISTEN_FD": strconv.Itoa(int(notASocket.Fd()))}, "DISPATCH_LISTEN_FD")
		},
		"DISPATCH_PPROF_PORT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_PPROF_PORT": "6060"}); boot.PprofAddr != "127.0.0.1:6060" {
				t.Errorf("PprofAddr = %q, want 127.0.0.1:6060", boot.PprofAddr)
			}
			if boot := resolveWith(t, nil); boot.PprofAddr != "" {
				t.Errorf("unset: PprofAddr = %q, want none", boot.PprofAddr)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_PPROF_PORT": "0"}); boot.PprofAddr != "127.0.0.1:0" {
				t.Errorf("0: PprofAddr = %q, want 127.0.0.1:0, a port the kernel chooses", boot.PprofAddr)
			}
			refusedWith(t, map[string]string{"DISPATCH_PPROF_PORT": "65536"}, "DISPATCH_PPROF_PORT")
		},
		"DISPATCH_MAX_LIVE_ROOMS": func(t *testing.T) {
			documentCapReachesTheService(t, "DISPATCH_MAX_LIVE_ROOMS", func(rooms, _ int) int { return rooms })
		},
		"DISPATCH_MAX_DOC_CONNECTIONS": func(t *testing.T) {
			documentCapReachesTheService(t, "DISPATCH_MAX_DOC_CONNECTIONS", func(_, connections int) int { return connections })
		},
		"DISPATCH_SERVER_URL": func(t *testing.T) {
			if cfg, err := envoyJSON(t, map[string]string{"DISPATCH_SERVER_URL": "https://from-the-table.example"}); err != nil || cfg.Dispatch.ServerURL != "https://from-the-table.example" {
				t.Errorf("set: %+v, %v; want the variable over envoy.json", cfg, err)
			}
			if cfg, err := envoyJSON(t, nil); err != nil || cfg.Dispatch.ServerURL != "https://from-envoy-json.example" {
				t.Errorf("unset: %+v, %v; want envoy.json's", cfg, err)
			}
			if _, err := envoyJSON(t, map[string]string{"DISPATCH_SERVER_URL": ""}); err == nil || !strings.Contains(err.Error(), "DISPATCH_SERVER_URL") {
				t.Errorf("set but empty: err = %v, want a refusal naming DISPATCH_SERVER_URL", err)
			}
		},
		"DISPATCH_SERVED_ORIGINS": servedOriginsReachTheirReaders,
		"DISPATCH_FORMER_ORIGINS": formerOriginsReachTheirReaders,
		// Boot parses each entry, trimmed, as a CIDR, and the router is handed them as boot parsed
		// them, under which it resolves every request's caller address
		// (TestAConfiguredPeerIsReadSecondFromTheRight drives that end to end, and
		// TestTheTrustedProxyRangesSettingRefusals each refusal).
		"DISPATCH_TRUSTED_PROXY_RANGES": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": " 192.0.2.0/24 , 2001:db8:100::/48 "})
			const want = "[192.0.2.0/24 2001:db8:100::/48]"
			if got := fmt.Sprint(boot.TrustedProxyRanges); got != want {
				t.Errorf("TrustedProxyRanges = %s, want %s", got, want)
			}
			if got := fmt.Sprint(appContextOptions(boot, routes.AppContextOptions{}).TrustedProxyRanges); got != want {
				t.Errorf("appContextOptions hands the router TrustedProxyRanges %s, want %s", got, want)
			}
			if unset := resolveWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": " "}); unset.TrustedProxyRanges != nil {
				t.Errorf("a value of whitespace: TrustedProxyRanges = %s, want none", unset.TrustedProxyRanges)
			}
			refusedWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": "192.0.2.0/24,example.com"}, "DISPATCH_TRUSTED_PROXY_RANGES entry 2 of 2 must be a CIDR")
		},
		"NATS_URLS": func(t *testing.T) {
			if cfg, err := envoyJSON(t, map[string]string{"NATS_URLS": "nats://one:4222, nats://two:4222"}); err != nil || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://one:4222", "nats://two:4222"}) {
				t.Errorf("set: %+v, %v; want the variable over envoy.json", cfg, err)
			}
			if cfg, err := envoyJSON(t, nil); err != nil || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://from-envoy-json:4222"}) {
				t.Errorf("unset: %+v, %v; want envoy.json's envoy.natsUrls", cfg, err)
			}
			if _, err := envoyJSON(t, map[string]string{"NATS_URLS": ""}); err == nil || !strings.Contains(err.Error(), "NATS_URLS") {
				t.Errorf("set but empty: err = %v, want a refusal naming NATS_URLS", err)
			}
		},
		"XDG_CONFIG_HOME": func(t *testing.T) {
			configHome := filepath.Dir(filepath.Dir(writeFile(t, filepath.Join("legion", "envoy.json"),
				`{"envoy": {"natsUrls": ["nats://from-config-home:4222"]}, "dispatch": {"serverUrl": "https://from-config-home.example"}}`)))
			if cfg, err := envoyJSON(t, map[string]string{"XDG_CONFIG_HOME": configHome}); err != nil || cfg.Dispatch.ServerURL != "https://from-config-home.example" || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://from-config-home:4222"}) {
				t.Errorf("set: %+v, %v; want %s/legion/envoy.json's", cfg, err, configHome)
			}
			for name, values := range map[string]map[string]string{"unset": nil, "set but empty": {"XDG_CONFIG_HOME": ""}} {
				if cfg, err := envoyJSON(t, values); err != nil || cfg.Dispatch.ServerURL != "https://from-envoy-json.example" {
					t.Errorf("%s: %+v, %v; want ~/.config/legion/envoy.json's", name, cfg, err)
				}
			}
			if _, err := envoyJSON(t, map[string]string{"XDG_CONFIG_HOME": "relative"}); err == nil || err.Error() != `XDG_CONFIG_HOME is "relative", which is not an absolute path` {
				t.Errorf("relative: err = %v, want a refusal naming XDG_CONFIG_HOME and its value", err)
			}
		},
		"XDG_RUNTIME_DIR": func(t *testing.T) {
			// The directory the agent's socket is made in, handed to the API server's listener;
			// unset, the listener makes a directory of its own.
			runtime := t.TempDir()
			if boot := resolveWith(t, map[string]string{"XDG_RUNTIME_DIR": " " + runtime + " "}); boot.RuntimeDir != runtime {
				t.Errorf("RuntimeDir = %q, want %q", boot.RuntimeDir, runtime)
			}
			if boot := resolveWith(t, map[string]string{}); boot.RuntimeDir != "" {
				t.Errorf("unset: RuntimeDir = %q, want empty", boot.RuntimeDir)
			}
		},
		"ENVOY_ALLOW_REMOTE_NATS": func(t *testing.T) {
			const remote = "nats://nats.example:4222"
			if err := natsConnect(nil, remote); !errors.Is(err, bus.ErrRemoteNATS) {
				t.Errorf("unset: connect %s = %v, want a refusal", remote, err)
			}
			// Allowed, the connect goes on to the credential, which here fails before any dial.
			if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "NATS_NKEY_SEED": "not a seed"}, remote); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "NATS_NKEY_SEED") {
				t.Errorf("ENVOY_ALLOW_REMOTE_NATS=1: connect %s = %v, want it past the refusal", remote, err)
			}
			if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"})); err == nil || !strings.Contains(err.Error(), "ENVOY_ALLOW_REMOTE_NATS") {
				t.Errorf("dev sign-in with ENVOY_ALLOW_REMOTE_NATS=1: err = %v, want a refusal naming it", err)
			}
		},
		"ENVOY_NATS_SOCKS5_PROXY": func(t *testing.T) {
			// With the reach opted in, the refusal is the address check's: a URL is not host:port.
			// The connect through a proxy the setting names is TestTheNATSSOCKS5ProxyCarriesTheConnect,
			// whose ten seconds of the bus's tries run beside the package's other tests.
			if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": "socks5://127.0.0.1:1055"}, localNATS); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "ENVOY_NATS_SOCKS5_PROXY") || !strings.Contains(err.Error(), "is a URL") {
				t.Errorf("ENVOY_NATS_SOCKS5_PROXY=socks5://127.0.0.1:1055: err = %v, want the address refused as a URL, naming the setting", err)
			}
		},
		"ENVOY_NATS_REPLICAS": func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.NATSReplicas != 1 {
				t.Errorf("unset: NATSReplicas = %d, want 1", boot.NATSReplicas)
			}
			if boot := resolveWith(t, map[string]string{"ENVOY_NATS_REPLICAS": " 3 "}); boot.NATSReplicas != 3 {
				t.Errorf("NATSReplicas = %d, want 3", boot.NATSReplicas)
			}
			for _, value := range []string{"0", "-1", "6", "x"} {
				refusedWith(t, map[string]string{"ENVOY_NATS_REPLICAS": value}, fmt.Sprintf("invalid ENVOY_NATS_REPLICAS %q", value))
			}
			// Its three readers, on a single server, which refuses a create at more than one copy
			// and names the setting: the stream main's publisher reconciles
			// (dispatchStreamOptions) on its first connection, in the background, so the refusal
			// reaches the reconnect hook's logged error (dispatchStart.awaitHookFailure), the
			// webhook sweeper's bucket (webhookSweeper's Open) and the bucket redeliver-webhooks
			// opens. stream_replicas_test.go raises the same on a cluster.
			_, url := testnats.Start(t)
			three := map[string]string{"ENVOY_NATS_REPLICAS": "3"}
			refused := connectDispatchStream(t, []string{url}, three)
			refusal := refused.awaitHookFailure(t)
			refused.client.Close()
			if !strings.Contains(refusal.Error, "ENVOY_NATS_REPLICAS=3: ") {
				t.Errorf("the stream at ENVOY_NATS_REPLICAS=3 on one server: logged %q, want the server's refusal naming the setting", refusal.Error)
			}
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream()
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if info, err := js.StreamInfo(bus.Stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Errorf("after the refused start at ENVOY_NATS_REPLICAS=3 the stream is %+v (%v), want none created", info, err)
			}
			client := startDispatchStream(t, []string{url}, nil)
			key, pemText := githubapptest.Key(t)
			app := &auth.AppConfig{ClientID: replicasTestClientID, PEM: pemText}
			// The sweep's App client and redeliver-webhooks both read the GitHub rate limits
			// every process shares, so each needs the database that holds them.
			database := storetest.Open(t)
			sweeper, err := webhookSweeper(client, database, app, "", resolveWith(t, three).NATSReplicas)
			if err != nil {
				t.Fatalf("build the webhook sweeper: %v", err)
			}
			if _, err := sweeper.Open(t.Context()); err == nil || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=3: ") {
				t.Errorf("the redelivery bucket at ENVOY_NATS_REPLICAS=3 on one server: err = %v, want the server's refusal naming the setting", err)
			}
			github := githubapptest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
			for value, want := range map[string]string{"3": "ENVOY_NATS_REPLICAS=3: ", "6": `invalid ENVOY_NATS_REPLICAS "6"`} {
				var stdout, stderr bytes.Buffer
				code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
					"NATS_URLS":                url,
					"DATABASE_URL":             database.Pool.Config().ConnString(),
					"XDG_CONFIG_HOME":          t.TempDir(),
					"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
					"DISPATCH_APP_PEM_B64":     pemText,
					"DISPATCH_GITHUB_API_BASE": github.URL(),
					"ENVOY_NATS_REPLICAS":      value,
				}), &stdout, &stderr)
				if code != 1 || !strings.Contains(stdout.String(), want) {
					t.Errorf("redeliver-webhooks with ENVOY_NATS_REPLICAS=%s on one server: exit %d, stdout %q; want 1 and %q", value, code, stdout.String(), want)
				}
			}
		},
		"ENVOY_STREAM_MAX_BYTES": func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.StreamMaxBytes != 0 {
				t.Errorf("unset: StreamMaxBytes = %d, want 0, no limit set", boot.StreamMaxBytes)
			}
			if boot := resolveWith(t, map[string]string{"ENVOY_STREAM_MAX_BYTES": " 1048576 "}); boot.StreamMaxBytes != 1<<20 {
				t.Errorf("StreamMaxBytes = %d, want %d", boot.StreamMaxBytes, 1<<20)
			}
			for _, value := range []string{"0", "-5", "x"} {
				refusedWith(t, map[string]string{"ENVOY_STREAM_MAX_BYTES": value}, fmt.Sprintf("invalid ENVOY_STREAM_MAX_BYTES %q", value))
			}
			// Its reader: the stream main's publisher creates (dispatchStreamOptions) holds the
			// limit and refuses new messages once full.
			_, url := testnats.Start(t)
			client := startDispatchStream(t, []string{url}, map[string]string{"ENVOY_STREAM_MAX_BYTES": "1048576"})
			info, err := client.JS().StreamInfo(bus.Stream)
			if err != nil || info.Config.MaxBytes != 1<<20 || info.Config.Discard != natsgo.DiscardNew {
				t.Errorf("stream = %+v, %v; want a byte limit of %d discarding new", info, err, 1<<20)
			}
		},
		"NATS_NKEY_SEED": func(t *testing.T) {
			if err := natsConnect(map[string]string{"NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED does not hold a valid nkey seed") {
				t.Errorf("NATS_NKEY_SEED: err = %v, want the seed refused", err)
			}
			file := writeFile(t, "seed", "  not a seed either\n")
			if err := natsConnect(map[string]string{"NATS_NKEY_SEED_FILE": file, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE ("+file+")") {
				t.Errorf("both set: err = %v, want the file to win", err)
			}
			if err := natsConnect(map[string]string{"NATS_NKEY_SEED_FILE": ""}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE is set but empty") {
				t.Errorf("NATS_NKEY_SEED_FILE set but empty: err = %v, want it refused", err)
			}
		},
		"NATS_SERVICE_TOKEN_FILE": func(t *testing.T) {
			// A token file that could not be read is named by the variable and the system's reason,
			// never its path: the path is where a person who pasted the token itself put it.
			missing := filepath.Join(t.TempDir(), "missing")
			err := natsConnect(map[string]string{"NATS_SERVICE_TOKEN_FILE": missing}, localNATS)
			if err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE names a service token file that could not be read: open: no such file or directory") || strings.Contains(err.Error(), missing) {
				t.Errorf("NATS_SERVICE_TOKEN_FILE: err = %v, want the missing token file refused by its variable and reason, not its path", err)
			}
			token := writeFile(t, "token", "a.b.c\n")
			if err := natsConnect(map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE and NATS_NKEY_SEED are both set") {
				t.Errorf("beside a seed: err = %v, want both named", err)
			}
		},
		"NATS_SERVICE_GOOGLE_AUDIENCE": func(t *testing.T) {
			if err := natsConnect(map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": " "}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_GOOGLE_AUDIENCE is set but empty") {
				t.Errorf("NATS_SERVICE_GOOGLE_AUDIENCE: err = %v, want the empty audience refused", err)
			}
		},
		"DISPATCH_NATS_DISABLED": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "1"})
			if !boot.NATSDisabled {
				t.Error("DISPATCH_NATS_DISABLED=1: NATS on")
			}
			// No outbox runs without NATS, so no mention's send waits on events nothing will send.
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.OutboxPublishes {
				t.Error("DISPATCH_NATS_DISABLED=1: the router is handed OutboxPublishes = true, want false")
			}
			boot = resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "true"})
			if boot.NATSDisabled {
				t.Error("DISPATCH_NATS_DISABLED=true: NATS off, want only 1 to turn it off")
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); !options.OutboxPublishes {
				t.Error("NATS on: the router is handed OutboxPublishes = false, want true: the outbox publishes, and a mention's send keeps its order behind the events it still owes")
			}
		},
		"DISPATCH_SEARCH_FILL": func(t *testing.T) {
			for value, off := range map[string]bool{"": false, "on": false, "off": true} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}); boot.SearchFillOff != off {
					t.Errorf("DISPATCH_SEARCH_FILL=%q: SearchFillOff = %v, want %v", value, boot.SearchFillOff, off)
				}
			}
			for _, value := range []string{"OFF", "Off", " off", "0", "false", "no", "yes", "1"} {
				refusedWith(t, map[string]string{"DISPATCH_SEARCH_FILL": value}, `DISPATCH_SEARCH_FILL="`+value+`" (expected on or off)`)
			}
		},
		"DISPATCH_SEARCH_HEDGE_AFTER": func(t *testing.T) {
			// A positive Go duration below the bound on a search statement, whitespace at either
			// end ignored, handed to the router, which passes it to the API's dependencies
			// (routes.BuildAppContext), as the DISPATCH_LEGION_STATUS_SCOPE case reads it. Unset or
			// empty, it is 0, no hedge. Any other value refuses the boot, naming the variable and
			// the value.
			for value, want := range map[string]time.Duration{"": 0, " ": 0, "9s": 9 * time.Second, " 9s ": 9 * time.Second, "14.999s": 14999 * time.Millisecond, "1ms": time.Millisecond} {
				boot := resolveWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value})
				if boot.SearchHedgeAfter != want {
					t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: SearchHedgeAfter = %s, want %s", value, boot.SearchHedgeAfter, want)
				}
				if options := appContextOptions(boot, routes.AppContextOptions{}); options.SearchHedgeAfter != want {
					t.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q: the router is handed SearchHedgeAfter = %s, want %s", value, options.SearchHedgeAfter, want)
				}
			}
			for _, value := range []string{"0", "0s", "-9s", "15s", "1m", "9", "nine seconds"} {
				refusedWith(t, map[string]string{"DISPATCH_SEARCH_HEDGE_AFTER": value},
					`DISPATCH_SEARCH_HEDGE_AFTER="`+value+`" (expected a positive Go duration below 15s`)
			}
		},
		"ENVOY_URL": func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.EnvoyURL != "http://127.0.0.1:9020" {
				t.Errorf("unset: EnvoyURL = %q", boot.EnvoyURL)
			}
			if boot := resolveWith(t, map[string]string{"ENVOY_URL": "http://listener.example:9020/"}); boot.EnvoyURL != "http://listener.example:9020" {
				t.Errorf("EnvoyURL = %q", boot.EnvoyURL)
			}
			refusedWith(t, map[string]string{"ENVOY_URL": "listener.example:9020"}, "ENVOY_URL")
		},
		"ENVOY_SESSION_LIVE_WINDOW": func(t *testing.T) {
			// The window the outbox judges a role route's holder by (roleHolderWindows,
			// roles.NewBuckets): a holder that registered 10 minutes ago is live under a window
			// the deployment widened, and unresponsive under the compiled five minutes, which
			// holds its event pending rather than forwarding it.
			holder := session.SessionEntry{UpdatedAt: time.Now().Add(-10 * time.Minute).UnixMilli()}
			if state := resolveWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "30m"}).RoleHolderWindows.EntryState(holder); state != session.Live {
				t.Errorf("ENVOY_SESSION_LIVE_WINDOW=30m: a holder that registered 10m ago reads %s, want live", state)
			}
			if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != session.Unresponsive {
				t.Errorf("unset: a holder that registered 10m ago reads %s, want unresponsive on the compiled 5m window", state)
			}
			refusedWith(t, map[string]string{"ENVOY_SESSION_LIVE_WINDOW": "0s"}, "ENVOY_SESSION_LIVE_WINDOW")
		},
		"ENVOY_SESSION_GONE_HORIZON": func(t *testing.T) {
			// The horizon that decides whether a stalled holder's event waits for it or is
			// counted reached with nothing sent (forwardOf). A deployment that raises it for a
			// stall longer than an hour raises it here too: with the raise in the listener
			// alone, Dispatch calls gone a holder whose role that listener still keeps, and the
			// event reaches it never (dispatch://INFRA-392).
			holder := session.SessionEntry{UpdatedAt: time.Now().Add(-90 * time.Minute).UnixMilli()}
			if state := resolveWith(t, map[string]string{"ENVOY_SESSION_GONE_HORIZON": "3h"}).RoleHolderWindows.EntryState(holder); state != session.Unresponsive {
				t.Errorf("ENVOY_SESSION_GONE_HORIZON=3h: a holder that registered 90m ago reads %s, want unresponsive", state)
			}
			if state := resolveWith(t, nil).RoleHolderWindows.EntryState(holder); state != session.Gone {
				t.Errorf("unset: a holder that registered 90m ago reads %s, want gone on the compiled 1h horizon", state)
			}
			refusedWith(t, map[string]string{"ENVOY_SESSION_GONE_HORIZON": "-1m"}, "ENVOY_SESSION_GONE_HORIZON")
		},
		"ENVOY_TOKEN": func(t *testing.T) {
			// The bearer the Envoy listener receives when a signed-in human's GET /api/v1/agents
			// reads its sessions.
			sent := func(overrides map[string]string) string {
				t.Helper()
				authorization := make(chan string, 1)
				listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					authorization <- r.Header.Get("Authorization")
					_, _ = w.Write([]byte("[]"))
				}))
				defer listener.Close()
				overrides["ENVOY_URL"] = listener.URL
				request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice")
				response := httptest.NewRecorder()
				routerFor(t, resolveWith(t, overrides), routes.AppContextOptions{Store: storetest.Open(t)}).ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("GET /api/v1/agents: %d %s", response.Code, response.Body.String())
				}
				select {
				case got := <-authorization:
					return got
				default:
					t.Fatal("GET /api/v1/agents answered without calling the listener")
					return ""
				}
			}
			if got := sent(map[string]string{"ENVOY_TOKEN": "listener-token"}); got != "Bearer listener-token" {
				t.Errorf("ENVOY_TOKEN=listener-token: the listener received Authorization %q", got)
			}
			if got := sent(map[string]string{}); got != "" {
				t.Errorf("unset: the listener received Authorization %q, want none", got)
			}
		},
		"ENVOY_ACCOUNT_TOKEN_FILE": func(t *testing.T) {
			// The bearer the Envoy listener receives on GET /api/v1/agents's read of its sessions:
			// what the file holds when the call is made, trimmed, in ENVOY_TOKEN's place; beside
			// ENVOY_TOKEN, the file's token, again after the listener's 401 (the file read once
			// more), and the shared token only once the listener has refused it twice, as a
			// listener of the release before refuses it.
			tokenFile := writeFile(t, "listener-account-token", "account-token\n")
			if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": " " + tokenFile + " "}, "Bearer account-token"); strings.Join(got, ",") != "Bearer account-token" {
				t.Errorf("ENVOY_ACCOUNT_TOKEN_FILE: the listener received Authorization %q, want the file's token alone", got)
			}
			if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_TOKEN_FILE": tokenFile, "ENVOY_TOKEN": "listener-token"}, "Bearer listener-token"); strings.Join(got, ",") != "Bearer account-token,Bearer account-token,Bearer listener-token" {
				t.Errorf("both set: the listener received Authorization %q, want the file's token twice, then on its second 401 the shared token", got)
			}
		},
		"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": func(t *testing.T) {
			// The bearer the Envoy listener receives is the identity token the metadata server
			// minted for the audience, trimmed; set with ENVOY_ACCOUNT_TOKEN_FILE, startup is
			// refused, naming both.
			const minted = "eyJhbGciOiJub25lIn0.eyJleHAiOjQxMDI0NDQ4MDB9.c2ln"
			audiences := make(chan string, 1)
			metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Metadata-Flavor", "Google")
				if r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/identity" {
					select {
					case audiences <- r.URL.Query().Get("audience"):
					default:
					}
					_, _ = w.Write([]byte(minted))
					return
				}
				http.NotFound(w, r)
			}))
			defer metadata.Close()
			t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
			if got := listenerBearers(t, map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": " envoy-listener "}, "Bearer "+minted); strings.Join(got, ",") != "Bearer "+minted {
				t.Errorf("ENVOY_ACCOUNT_GOOGLE_AUDIENCE: the listener received Authorization %q, want the minted token alone", got)
			}
			if got := <-audiences; got != "envoy-listener" {
				t.Errorf("the metadata server was asked for audience %q, want envoy-listener", got)
			}
			refusedWith(t, map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "envoy-listener", "ENVOY_ACCOUNT_TOKEN_FILE": "/run/token"}, "ENVOY_ACCOUNT_GOOGLE_AUDIENCE")
		},
		"DISPATCH_PROJECT_OWNER_FALLBACK": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_OWNER_FALLBACK": " operator@example.com "}); boot.ProjectOwnerFallback != "operator@example.com" {
				t.Errorf("ProjectOwnerFallback = %q", boot.ProjectOwnerFallback)
			}
			if boot := resolveWith(t, nil); boot.ProjectOwnerFallback != "" {
				t.Errorf("unset: ProjectOwnerFallback = %q", boot.ProjectOwnerFallback)
			}
			for _, value := range []string{"Operator@example.com", "operator", "operator@", "@example.com", "operator@example.com,carol@example.com", "op erator@example.com"} {
				refusedWith(t, map[string]string{"DISPATCH_PROJECT_OWNER_FALLBACK": value}, "DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email")
			}
			// Its reader, the boot's owner check (store.EnsureProjectOwners), is
			// TestTheOwnerFallbackGrantsAnOwnerAtBoot, whose two process boots run beside the
			// package's other tests.
		},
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
			const garbageArmour = "-----BEGIN RSA PRIVATE KEY-----\nbm90IGEga2V5\n-----END RSA PRIVATE KEY-----\n"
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
		"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": " 05341243 "})
			if boot.VerdictAppID != "5341243" {
				t.Errorf("legacy VerdictAppID = %q, want %q", boot.VerdictAppID, "5341243")
			}
			var logged cmdtest.LockedBuffer
			logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
			for _, value := range []string{"x", "0", "-1", "5341243x", "5 341 243"} {
				start := len(logged.String())
				if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": value}); boot.VerdictAppID != value {
					t.Errorf("legacy %q: VerdictAppID = %q, want an unmatched value", value, boot.VerdictAppID)
				}
				var warning struct {
					Level   string `json:"level"`
					Message string `json:"msg"`
					Value   string `json:"value"`
				}
				if err := json.Unmarshal([]byte(logged.String()[start:]), &warning); err != nil || warning.Level != "WARN" || warning.Value != value || !strings.Contains(warning.Message, "DISPATCH_REVIEWER_APP_ID") {
					t.Errorf("invalid legacy value %q: warning = %+v, decode error = %v", value, warning, err)
				}
			}
			// The former setting supplies the same verdict App ID as the current setting.
			_, url := testnats.Start(t)
			_, pemText := githubapptest.Key(t)
			reconciler, err := ciReconciler(startDispatchStream(t, []string{url}, nil), &store.Store{},
				&auth.AppConfig{ClientID: "Iv1.reviewer", PEM: pemText}, "", boot.VerdictAppID, cireconcile.Interval, &registeredInstance{}, nil, newCIVerifyWatch(), refs.Renames{})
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
			_, pemText := githubapptest.Key(t)
			reconciler, err := ciReconciler(startDispatchStream(t, []string{url}, nil), &store.Store{},
				&auth.AppConfig{ClientID: "Iv1.verdict", PEM: pemText}, "", boot.VerdictAppID, cireconcile.Interval, &registeredInstance{}, nil, newCIVerifyWatch(), refs.Renames{})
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
		"DISPATCH_SIGNING_KEY": func(t *testing.T) {
			dataDir := t.TempDir()
			fingerprints := func(setting string) []string {
				t.Helper()
				keys, err := auth.ParseSigningKeys(setting)
				if err != nil {
					t.Fatalf("ParseSigningKeys(%q): %v", setting, err)
				}
				return keys.Fingerprints()
			}
			for _, setting := range []string{"table-key", "new-key table-key", "new-key\ntable-key\n"} {
				key, err := sessionSigningKey(resolveWith(t, map[string]string{"DISPATCH_SIGNING_KEY": setting}), dataDir)
				if want := fingerprints(setting); err != nil || !slices.Equal(key.Fingerprints(), want) {
					t.Errorf("set to %q: keys %q, %v; want %q", setting, key.Fingerprints(), err, want)
				}
			}
			for setting, naming := range map[string]string{"new-key  table-key": "entry 2 of 3 is empty", "table-key new-key table-key": "entry 3 of 3 repeats entry 1"} {
				_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_SIGNING_KEY": setting}))
				if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNING_KEY") || !strings.Contains(err.Error(), naming) {
					t.Errorf("set to %q: err = %v, want a refusal naming DISPATCH_SIGNING_KEY and %q", setting, err, naming)
				} else if strings.Contains(err.Error(), "table-key") || strings.Contains(err.Error(), "new-key") {
					t.Errorf("set to %q: the refusal %q names a key", setting, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dataDir, "signing-key")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("set: the data dir's signing-key file was touched (%v)", err)
			}
			first, err := sessionSigningKey(resolveWith(t, nil), dataDir)
			if err != nil || len(first.Fingerprints()) != 1 {
				t.Fatalf("unset: keys %q, %v; want the file's one key", first.Fingerprints(), err)
			}
			if again, err := sessionSigningKey(resolveWith(t, nil), dataDir); err != nil || !slices.Equal(again.Fingerprints(), first.Fingerprints()) {
				t.Errorf("unset again: keys %q, %v; want the file's %q", again.Fingerprints(), err, first.Fingerprints())
			}
			if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_SIGNING_KEY": "table-key"})); err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNING_KEY") {
				t.Errorf("dev sign-in with a key: err = %v, want a refusal naming DISPATCH_SIGNING_KEY", err)
			}
			// The people store main builds (openPeople) seals under the keys main signs cookies with:
			// with a new key put first, it still opens a refresh token sealed under the key before.
			t.Run("people store", func(t *testing.T) {
				database := storetest.Open(t)
				if err := store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("table-key"), nil).SignIn(context.Background(), "alice@example.com", "refresh-sealed"); err != nil {
					t.Fatal(err)
				}
				people, key, err := openPeople(resolveWith(t, map[string]string{"DISPATCH_SIGNING_KEY": "new-key table-key"}), t.TempDir(), database.Pool, nil)
				if want := fingerprints("new-key table-key"); err != nil || !slices.Equal(key.Fingerprints(), want) {
					t.Fatalf("openPeople: keys %q, %v; want %q", key.Fingerprints(), err, want)
				}
				if membership, _, err := people.Membership(context.Background(), "alice@example.com"); err != nil || membership.RefreshToken != "refresh-sealed" {
					t.Errorf("the people store main builds read %#v, %v; want the token sealed under the earlier key", membership, err)
				}
			})
			// The boot's refusal of an empty signing-key file, unset, is
			// TestBootRefusesAnEmptySigningKeyFileWithoutPanicking, whose process boot runs beside
			// the package's other tests.

			// The key the router's sign-in seals the pool's refresh token under (main hands it to the
			// people store): the row holds the sealed form, and past the hour the membership check
			// opens it and renews the sign-in with the pool. A people store under another key, which
			// is what a rotated key leaves the stored rows to, opens none, even with the membership
			// confirmed minutes ago: the person is asked to sign in again without the pool being
			// asked, and the sign-in that follows works as before. The cookie's own key is the same in
			// both routers here, so the refusal is the refresh token's.
			t.Run("router", func(t *testing.T) {
				pool := signInPool(t, "dispatch-client", "client-secret")
				boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL()})
				database := storetest.Open(t)
				ageConfirmation := func() {
					t.Helper()
					if _, err := database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where confirmed_at is not null`); err != nil {
						t.Fatal(err)
					}
				}
				whoami := func(handler http.Handler, signedIn *httptest.ResponseRecorder) *httptest.ResponseRecorder {
					request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
					for _, cookie := range signedIn.Result().Cookies() {
						if cookie.Name == "dsession" {
							request.AddCookie(cookie)
						}
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					return response
				}
				handler := signInRouter(t, boot, store.NewPgPeopleStore(database.Pool, testSigningKey, nil))
				member := poolSignIn(t, handler, pool, "dispatch-members")
				if member.Code != http.StatusFound || !sessionCookieSet(member) {
					t.Fatalf("sign-in: the callback answered %d %s, want a signed-in redirect", member.Code, member.Body.String())
				}
				var stored string
				if err := database.Pool.QueryRow(context.Background(), `select refresh_token from people where email = 'alice@example.com'`).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(stored, "v1:") {
					t.Errorf("the sign-in stored the refresh token as %q, want it sealed in the v1: format", stored)
				}
				ageConfirmation()
				if response := whoami(handler, member); response.Code != http.StatusOK || pool.Refreshes() != 1 {
					t.Errorf("past the hour: whoami answered %d %s after %d refreshes, want 200 after one refresh with the opened token", response.Code, response.Body.String(), pool.Refreshes())
				}
				// The refresh just confirmed the membership; the rotated store opens none of it all the same.
				rotated := signInRouter(t, boot, store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("rotated-signing-key"), nil))
				if response := whoami(rotated, member); response.Code != http.StatusUnauthorized || errorCode(response) != "NO_IDENTITY" || pool.Refreshes() != 1 {
					t.Errorf("a refresh token sealed under another key: whoami answered %d %s after %d refreshes, want 401 NO_IDENTITY with the pool not asked", response.Code, response.Body.String(), pool.Refreshes())
				}
				again := poolSignIn(t, rotated, pool, "dispatch-members")
				if again.Code != http.StatusFound || !sessionCookieSet(again) {
					t.Fatalf("signing in again: the callback answered %d %s, want a signed-in redirect", again.Code, again.Body.String())
				}
				ageConfirmation()
				if response := whoami(rotated, again); response.Code != http.StatusOK || pool.Refreshes() != 2 {
					t.Errorf("signed in again, past the hour: whoami answered %d %s after %d refreshes, want 200 after a second refresh", response.Code, response.Body.String(), pool.Refreshes())
				}
			})
		},
		"DISPATCH_INSECURE_COOKIE": func(t *testing.T) {
			// The flag as the router's cookies carry it: the state cookie GET /auth/start sets.
			pool := signInPool(t, "dispatch-client", "client-secret")
			for value, insecure := range map[string]bool{"": false, "1": true, "false": true} {
				response := startSignIn(t, signInRouter(t, resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_INSECURE_COOKIE": value}), peopleStore(t)))
				cookies := response.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Secure == insecure {
					t.Errorf("DISPATCH_INSECURE_COOKIE=%q: /auth/start set %v, want one state cookie with Secure %t", value, cookies, !insecure)
				}
			}
		},
		"DISPATCH_OIDC_ISSUER": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example", "DISPATCH_OIDC_AUDIENCE": "dispatch"})
			if boot.OIDCIssuer != "https://issuer.example" {
				t.Errorf("OIDCIssuer = %q", boot.OIDCIssuer)
			}
			refusedWith(t, map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch"}, "DISPATCH_OIDC_ISSUER")
		},
		"DISPATCH_OIDC_AUDIENCE": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example", "DISPATCH_OIDC_AUDIENCE": "dispatch"})
			if boot.OIDCAudience != "dispatch" {
				t.Errorf("OIDCAudience = %q", boot.OIDCAudience)
			}
			refusedWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": "https://issuer.example"}, "DISPATCH_OIDC_AUDIENCE")
		},
		"DISPATCH_AGENT_SECRETS_URL": func(t *testing.T) {
			tokenFile := writeFile(t, "account-token", "account-token")
			if boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example/", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile}); boot.AgentSecretsURL != "https://broker.example" {
				t.Errorf("AgentSecretsURL = %q", boot.AgentSecretsURL)
			}
			refusedWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example/v1", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile}, "DISPATCH_AGENT_SECRETS_URL")
			// The broker the router relays credential requests to, which it asks for alice's
			// pending and expired requests; without one it has none, and the pending list answers
			// null.
			t.Run("router", func(t *testing.T) {
				if got := brokerReceived(t, "account-token"); !strings.HasPrefix(got, "GET /v1/pending?approver=alice&state=pending&state=expired ") {
					t.Errorf("the broker DISPATCH_AGENT_SECRETS_URL names received %q, want alice's pending and expired requests", got)
				}
				request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/credential-requests?approver=me", nil), "alice")
				response := httptest.NewRecorder()
				routerFor(t, resolveWith(t, nil), routes.AppContextOptions{}).ServeHTTP(response, request)
				if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
					t.Errorf("unset: GET /api/v1/credential-requests answered %d %s, want 200 null", response.Code, response.Body.String())
				}
			})
		},
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": func(t *testing.T) {
			broker := map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example"}
			refusedWith(t, broker, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE")
			broker["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = " /var/run/secrets/broker/token "
			if boot := resolveWith(t, broker); boot.AgentSecretsTokenFile != "/var/run/secrets/broker/token" {
				t.Errorf("AgentSecretsTokenFile = %q, want the trimmed path", boot.AgentSecretsTokenFile)
			}
			// The path is never read at boot: the client reads it on each call, since the kubelet
			// rewrites a projected token in place.
			missing := filepath.Join(t.TempDir(), "missing")
			if boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": missing}); boot.AgentSecretsTokenFile != missing {
				t.Errorf("AgentSecretsTokenFile = %q, want the path a boot does not read", boot.AgentSecretsTokenFile)
			}
			// Without a broker URL nothing is required and no client is built.
			if boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": missing}); boot.AgentSecretsTokenFile != "" {
				t.Errorf("no broker: AgentSecretsTokenFile = %q", boot.AgentSecretsTokenFile)
			}
			// The bearer the broker receives on the router's relay: the file's trimmed contents.
			t.Run("router", func(t *testing.T) {
				if got := brokerReceived(t, " account-token\n"); !strings.HasSuffix(got, " Bearer account-token") {
					t.Errorf("the broker received %q, want Authorization Bearer account-token", got)
				}
			})
		},
		"DISPATCH_PROOF_ORIGINS": func(t *testing.T) {
			const public, inCluster = "https://dispatch.example", "http://dispatch.internal.example:8766"
			if boot := resolveWith(t, map[string]string{"DISPATCH_PROOF_ORIGINS": " " + public + " , " + inCluster + " "}); !slices.Equal(boot.ProofOrigins, []string{public, inCluster}) {
				t.Errorf("ProofOrigins = %q, want each entry trimmed", boot.ProofOrigins)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_PROOF_ORIGINS": " "}); boot.ProofOrigins != nil {
				t.Errorf("a blank value: ProofOrigins = %q, want none", boot.ProofOrigins)
			}
			refusedWith(t, map[string]string{"DISPATCH_PROOF_ORIGINS": public + ",," + inCluster}, "DISPATCH_PROOF_ORIGINS entry 2 of 3 is empty")
			refusedWith(t, map[string]string{"DISPATCH_PROOF_ORIGINS": public + "/"}, `DISPATCH_PROOF_ORIGINS entry 1 of 1 is "`+public+`/"`)
			// What the verifier main builds takes from it is TestDispatchReadsItsProofOrigins'.
		},
		"DISPATCH_EMBEDDER": func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.Embedder.Place != embed.PlaceBedrock {
				t.Errorf("unset: Embedder.Place = %q, want bedrock", boot.Embedder.Place)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_EMBEDDER": "bedrock"}); boot.Embedder.Place != embed.PlaceBedrock {
				t.Errorf("bedrock: Embedder.Place = %q", boot.Embedder.Place)
			}
			refusedWith(t, map[string]string{"DISPATCH_EMBEDDER": "cohere"}, `DISPATCH_EMBEDDER="cohere" (expected bedrock or azure)`)
			// The place newEmbedder builds: Azure's client, named by the endpoint's host.
			if embedder := azureEmbedderFor(t, nil); !strings.HasPrefix(embedder.Identity(), "azure:") {
				t.Errorf("DISPATCH_EMBEDDER=azure built %s, want an Azure identity", embedder.Identity())
			}
		},
		"DISPATCH_AZURE_EMBED_ENDPOINT": func(t *testing.T) {
			boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": " https://Embed.Example/models/ "}))
			if boot.Embedder.AzureEndpoint != "https://Embed.Example/models/" {
				t.Errorf("AzureEndpoint = %q, want the trimmed URL", boot.Embedder.AzureEndpoint)
			}
			if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "https://Embed.Example/models/"}); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
				t.Errorf("Identity() = %q, want the endpoint's host", embedder.Identity())
			}
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": ""}), "DISPATCH_AZURE_EMBED_ENDPOINT is required")
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "http://embed.example/models"}), "DISPATCH_AZURE_EMBED_ENDPOINT=")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example/models"}, "DISPATCH_AZURE_EMBED_ENDPOINT set, but DISPATCH_EMBEDDER is unset")
		},
		"DISPATCH_AZURE_EMBED_DEPLOYMENT": func(t *testing.T) {
			if boot := resolveWith(t, azureEmbedEnvironment(nil)); boot.Embedder.AzureDeployment != "embed-v-4-0" {
				t.Errorf("unset: AzureDeployment = %q, want embed-v-4-0", boot.Embedder.AzureDeployment)
			}
			if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_DEPLOYMENT": " cohere-embed "}); embedder.Identity() != "azure:embed.example/cohere-embed" {
				t.Errorf("Identity() = %q, want the trimmed deployment", embedder.Identity())
			}
			refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_DEPLOYMENT": "cohere-embed"}, "DISPATCH_AZURE_EMBED_DEPLOYMENT set, but DISPATCH_EMBEDDER is unset")
		},
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": func(t *testing.T) {
			if embedder := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": " 90000 "}); embedder.Limits().BackgroundTokensPerMinute != 60_000 {
				t.Errorf("BackgroundTokensPerMinute = %d, want two thirds of 90,000", embedder.Limits().BackgroundTokensPerMinute)
			}
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": ""}), "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE is required")
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "0"}), `DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE="0"`)
			refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE set, but DISPATCH_EMBEDDER is unset")
		},
		"DISPATCH_AZURE_EMBED_KEY": func(t *testing.T) {
			if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": " bare-key "})); boot.Embedder.AzureKey != "bare-key" {
				t.Errorf("bare: AzureKey = %q", boot.Embedder.AzureKey)
			}
			file := writeFile(t, "azure-key", "  file-key\n")
			if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file})); boot.Embedder.AzureKey != "file-key" {
				t.Errorf("both: AzureKey = %q, want the file's", boot.Embedder.AzureKey)
			}
			if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY": "", "DISPATCH_AZURE_EMBED_KEY_FILE": file})); boot.Embedder.AzureKey != "file-key" {
				t.Errorf("file alone: AzureKey = %q, want the file's", boot.Embedder.AzureKey)
			}
			// An unreadable or blank file refuses, naming both variables and why, never the path,
			// rather than falling back to the bare key. A made-up seed pasted where the path goes
			// is named nowhere in the refusal.
			missing := filepath.Join(t.TempDir(), "missing")
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": missing}),
				"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place")
			const pastedSeed = "SUAMADEUPPASTEDSEEDSHAPE0123456789ABCDEFGHIJKLMNOPQRSTUV"
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": pastedSeed}),
				"DISPATCH_AZURE_EMBED_KEY_FILE names a file that cannot be read (it does not exist), and DISPATCH_AZURE_EMBED_KEY is not read in its place")
			if _, err := resolveBootConfig(bootEnvironment(azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": pastedSeed}))); err == nil || strings.Contains(err.Error(), pastedSeed[:10]) {
				t.Errorf("a seed pasted as DISPATCH_AZURE_EMBED_KEY_FILE: err = %v, want a refusal holding none of it", err)
			}
			blank := writeFile(t, "blank", "\n")
			refusedWith(t, azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": blank}),
				"DISPATCH_AZURE_EMBED_KEY_FILE names a file that is empty, and DISPATCH_AZURE_EMBED_KEY is not read in its place")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY": "bare-key"}, "DISPATCH_AZURE_EMBED_KEY set, but DISPATCH_EMBEDDER is unset")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file}, "DISPATCH_AZURE_EMBED_KEY_FILE set, but DISPATCH_EMBEDDER is unset")
			if _, ok := azureEmbedderFor(t, map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": file}).(*embed.AzureClient); !ok {
				t.Error("the key form built no Azure client")
			}
		},
		"DISPATCH_AZURE_TENANT_ID": func(t *testing.T) {
			if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))); boot.Embedder.AzureTenantID != "tenant" {
				t.Errorf("AzureTenantID = %q", boot.Embedder.AzureTenantID)
			}
			// The sign-in is shared: a Bedrock embedder beside an Azure answerer resolves, and the
			// three rows are read by the answerer.
			boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_TENANT_ID": " tenant "}))
			if boot.Embedder.Place != embed.PlaceBedrock || boot.Embedder.AzureTenantID != "" || boot.Answerer.TenantID != "tenant" {
				t.Errorf("bedrock embedder beside an azure answerer: Embedder.Place = %q, Embedder.AzureTenantID = %q, Answerer.TenantID = %q",
					boot.Embedder.Place, boot.Embedder.AzureTenantID, boot.Answerer.TenantID)
			}
			refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_TENANT_ID": ""})), "DISPATCH_AZURE_TENANT_ID missing")
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_TENANT_ID": ""}), "DISPATCH_AZURE_TENANT_ID missing")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_TENANT_ID": "tenant"}, "DISPATCH_AZURE_TENANT_ID set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure: the shared Azure sign-in is read by whichever of them is azure")
			if embedder := azureEmbedderFor(t, azureKeyless); embedder.Identity() != "azure:embed.example/embed-v-4-0" {
				t.Errorf("keyless: Identity() = %q", embedder.Identity())
			}
		},
		"DISPATCH_AZURE_CLIENT_ID": func(t *testing.T) {
			if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "}))); boot.Embedder.AzureClientID != "client" {
				t.Errorf("AzureClientID = %q", boot.Embedder.AzureClientID)
			}
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CLIENT_ID": " client "})); boot.Answerer.ClientID != "client" {
				t.Errorf("the answerer's ClientID = %q", boot.Answerer.ClientID)
			}
			refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_CLIENT_ID": ""})), "DISPATCH_AZURE_CLIENT_ID missing")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CLIENT_ID": "client"}, "DISPATCH_AZURE_CLIENT_ID set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure")
		},
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": func(t *testing.T) {
			// A path, read at each exchange, not at boot: a file that is not there yet boots.
			missing := filepath.Join(t.TempDir(), "token")
			if boot := resolveWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "}))); boot.Embedder.AzureTokenFile != missing {
				t.Errorf("AzureTokenFile = %q, want %q", boot.Embedder.AzureTokenFile, missing)
			}
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": " " + missing + " "})); boot.Answerer.FederatedToken != missing {
				t.Errorf("the answerer's FederatedToken = %q, want %q", boot.Answerer.FederatedToken, missing)
			}
			refusedWith(t, azureEmbedEnvironment(withOverrides(azureKeyless, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": ""})), "DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": missing}, "DISPATCH_AZURE_FEDERATED_TOKEN_FILE set, but neither DISPATCH_EMBEDDER nor DISPATCH_ANSWERER is azure")
		},
		"DISPATCH_ANSWERER": func(t *testing.T) {
			if boot := resolveWith(t, nil); boot.Answerer.Place != "" {
				t.Errorf("unset: Answerer.Place = %q, want no model configured", boot.Answerer.Place)
			}
			if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.Place != "azure" {
				t.Errorf("azure: Answerer.Place = %q", boot.Answerer.Place)
			}
			if boot := resolveWith(t, endpointChatEnvironment(nil)); boot.Answerer.Place != "endpoint" {
				t.Errorf("endpoint: Answerer.Place = %q", boot.Answerer.Place)
			}
			refusedWith(t, map[string]string{"DISPATCH_ANSWERER": "openai"}, `DISPATCH_ANSWERER="openai" (expected azure or endpoint)`)
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_ANSWERER": "Azure"}), `DISPATCH_ANSWERER="Azure" (expected azure or endpoint)`)
		},
		"DISPATCH_AZURE_CHAT_ENDPOINT": func(t *testing.T) {
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": " https://Chat.Example/models "})); boot.Answerer.Endpoint != "https://Chat.Example/models" {
				t.Errorf("Endpoint = %q, want the trimmed URL", boot.Answerer.Endpoint)
			}
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": ""}), "DISPATCH_AZURE_CHAT_ENDPOINT is required")
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "http://chat.example/models"}), "DISPATCH_AZURE_CHAT_ENDPOINT=")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "https://chat.example/models"}, "DISPATCH_AZURE_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is unset")
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": "https://chat.example/models"}), "DISPATCH_AZURE_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is endpoint")
		},
		"DISPATCH_AZURE_CHAT_DEPLOYMENT": func(t *testing.T) {
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": " gpt-5-chat "})); boot.Answerer.Model != "gpt-5-chat" {
				t.Errorf("Model = %q, want the trimmed deployment", boot.Answerer.Model)
			}
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": ""}), "DISPATCH_AZURE_CHAT_DEPLOYMENT is required")
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_DEPLOYMENT": "gpt-5-chat"}, "DISPATCH_AZURE_CHAT_DEPLOYMENT set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_AZURE_CHAT_API_VERSION": func(t *testing.T) {
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_API_VERSION": " 2024-05-01-preview "})); boot.Answerer.APIVersion != "2024-05-01-preview" {
				t.Errorf("APIVersion = %q, want the trimmed value", boot.Answerer.APIVersion)
			}
			if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.APIVersion != "" {
				t.Errorf("unset: APIVersion = %q, want no api-version sent", boot.Answerer.APIVersion)
			}
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_API_VERSION": "2024-05-01-preview"}, "DISPATCH_AZURE_CHAT_API_VERSION set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_AZURE_CHAT_SCOPE": func(t *testing.T) {
			if boot := resolveWith(t, azureChatEnvironment(nil)); boot.Answerer.Scope != embed.DefaultEntraScope {
				t.Errorf("unset: Scope = %q, want the embedder's %q", boot.Answerer.Scope, embed.DefaultEntraScope)
			}
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_SCOPE": " https://ai.azure.com/.default "})); boot.Answerer.Scope != "https://ai.azure.com/.default" {
				t.Errorf("Scope = %q, want the trimmed scope", boot.Answerer.Scope)
			}
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_SCOPE": "https://ai.azure.com/.default"}, "DISPATCH_AZURE_CHAT_SCOPE set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": func(t *testing.T) {
			if boot := resolveWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": " 90000 "})); boot.Answerer.TokensPerMinute != 90_000 {
				t.Errorf("TokensPerMinute = %d, want 90,000", boot.Answerer.TokensPerMinute)
			}
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": ""}), "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE is required")
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "0"}), `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE="0"`)
			refusedWith(t, map[string]string{"DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_CHAT_ENDPOINT": func(t *testing.T) {
			if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": " https://Chat.Example/v1 "})); boot.Answerer.Endpoint != "https://Chat.Example/v1" {
				t.Errorf("Endpoint = %q, want the trimmed URL", boot.Answerer.Endpoint)
			}
			if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": " http://chat.models.svc.cluster.local:4000 "})); boot.Answerer.Endpoint != "http://chat.models.svc.cluster.local:4000" {
				t.Errorf("Endpoint = %q, want the trimmed http URL on its cluster-local host", boot.Answerer.Endpoint)
			}
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": ""}), "DISPATCH_CHAT_ENDPOINT is required")
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": "http://chat.example/v1"}), `DISPATCH_CHAT_ENDPOINT="http://chat.example/v1" (an http URL is taken only on a cluster-local host`)
			refusedWith(t, map[string]string{"DISPATCH_CHAT_ENDPOINT": "https://chat.example/v1"}, "DISPATCH_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is unset")
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": "https://chat.example/v1"}), "DISPATCH_CHAT_ENDPOINT set, but DISPATCH_ANSWERER is azure")
		},
		"DISPATCH_CHAT_TOKEN_FILE": func(t *testing.T) {
			// A path, read on each call, not at boot: a file that is not there yet boots.
			missing := filepath.Join(t.TempDir(), "chat-token")
			if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKEN_FILE": " " + missing + " "})); boot.Answerer.TokenFile != missing {
				t.Errorf("TokenFile = %q, want %q", boot.Answerer.TokenFile, missing)
			}
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKEN_FILE": ""}), "DISPATCH_CHAT_TOKEN_FILE is required")
			refusedWith(t, map[string]string{"DISPATCH_CHAT_TOKEN_FILE": missing}, "DISPATCH_CHAT_TOKEN_FILE set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_CHAT_MODEL": func(t *testing.T) {
			if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_MODEL": " llama-3-70b "})); boot.Answerer.Model != "llama-3-70b" {
				t.Errorf("Model = %q, want the trimmed model", boot.Answerer.Model)
			}
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_MODEL": ""}), "DISPATCH_CHAT_MODEL is required")
			refusedWith(t, map[string]string{"DISPATCH_CHAT_MODEL": "llama-3-70b"}, "DISPATCH_CHAT_MODEL set, but DISPATCH_ANSWERER is unset")
		},
		"DISPATCH_CHAT_TOKENS_PER_MINUTE": func(t *testing.T) {
			if boot := resolveWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": " 90000 "})); boot.Answerer.TokensPerMinute != 90_000 {
				t.Errorf("TokensPerMinute = %d, want 90,000", boot.Answerer.TokensPerMinute)
			}
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": ""}), "DISPATCH_CHAT_TOKENS_PER_MINUTE is required")
			refusedWith(t, endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": "0"}), `DISPATCH_CHAT_TOKENS_PER_MINUTE="0"`)
			refusedWith(t, map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": "90000"}, "DISPATCH_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is unset")
			refusedWith(t, azureChatEnvironment(map[string]string{"DISPATCH_CHAT_TOKENS_PER_MINUTE": "90000"}), "DISPATCH_CHAT_TOKENS_PER_MINUTE set, but DISPATCH_ANSWERER is azure")
		},
		"DISPATCH_GOING_RUN_WINDOW": func(t *testing.T) {
			// Unset or empty, the window is contracts.GoingRunWindow; a Go duration, trimmed, is
			// the window the API's Deps carry, which every short answer's record keeps as its
			// ends_at (api's goingQuickTime).
			for _, unset := range []string{"", " "} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": unset}); boot.GoingRunWindow != contracts.GoingRunWindow {
					t.Errorf("DISPATCH_GOING_RUN_WINDOW=%q: GoingRunWindow = %v, want %v", unset, boot.GoingRunWindow, contracts.GoingRunWindow)
				}
			}
			const short = 3 * time.Second
			boot := resolveWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": " 3s "})
			if boot.GoingRunWindow != short {
				t.Errorf("DISPATCH_GOING_RUN_WINDOW=3s: GoingRunWindow = %v, want %v", boot.GoingRunWindow, short)
			}
			appCtx, err := appContextFor(t, boot, routes.AppContextOptions{})
			if err != nil {
				t.Fatalf("build the router: %v", err)
			}
			if got := appCtx.APIDeps().GoingRunWindow; got != short {
				t.Errorf("DISPATCH_GOING_RUN_WINDOW=3s: the API is handed GoingRunWindow = %v, want %v", got, short)
			}
			// A value that is no Go duration, a duration with no unit among them, one at or below
			// zero and one above contracts.GoingRunWindow refuse the boot, naming the setting.
			for _, invalid := range []string{"three seconds", "3", "0s", "-1s", (contracts.GoingRunWindow + time.Second).String()} {
				refusedWith(t, map[string]string{"DISPATCH_GOING_RUN_WINDOW": invalid},
					fmt.Sprintf("DISPATCH_GOING_RUN_WINDOW=%q (expected a positive Go duration", invalid))
			}
		},
		"DISPATCH_AGENT_SOCKET": func(t *testing.T) {
			// The agent process calls its server at the socket the setting names, under the secret its
			// standard input carries, and exits 0 once that input closes; unset, it refuses to start.
			var stderr bytes.Buffer
			if code := runAgent(context.Background(), envGetter(nil), strings.NewReader(""), &stderr); code != 2 || !strings.Contains(stderr.String(), "DISPATCH_AGENT_SOCKET is unset") {
				t.Errorf("unset: exit %d, stderr %q; want 2, naming DISPATCH_AGENT_SOCKET", code, stderr.String())
			}
			socket := testtmp.Socket(t, "agent.sock")
			hellos := serveAgentHellos(t, socket)
			secret := bytes.Repeat([]byte{7}, agentwire.SecretSize)
			stdin, server := io.Pipe()
			exited := make(chan int, 1)
			go func() {
				exited <- runAgent(context.Background(), envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": " " + socket + " "}), stdin, io.Discard)
			}()
			if _, err := server.Write(secret); err != nil {
				t.Fatalf("write the secret to the agent: %v", err)
			}
			select {
			case got := <-hellos:
				if !bytes.Equal(got, secret) {
					t.Errorf("the agent's hello carried the secret %x, want %x, which its standard input carried", got, secret)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the agent said no hello at the socket DISPATCH_AGENT_SOCKET names within 30 s")
			}
			_ = server.Close()
			select {
			case code := <-exited:
				if code != 0 {
					t.Errorf("the agent exited %d when its standard input closed, want 0", code)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the agent still ran 5 s after its standard input closed")
			}
		},
		"DISPATCH_DECISION_MODEL": func(t *testing.T) {
			if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL": " jev-latest "})); boot.Decision.Model != "jev-latest" {
				t.Errorf("Model = %q, want the trimmed model", boot.Decision.Model)
			}
			if boot := resolveWith(t, nil); boot.Decision.Model != "" {
				t.Errorf("unset: Model = %q, want no decision model", boot.Decision.Model)
			}
		},
		"DISPATCH_DECISION_MODEL_ENDPOINT": func(t *testing.T) {
			if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": " https://Decide.Example/base "})); boot.Decision.Endpoint != "https://Decide.Example/base" {
				t.Errorf("Endpoint = %q, want the trimmed URL", boot.Decision.Endpoint)
			}
			refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "http://decide.example"}), "DISPATCH_DECISION_MODEL_ENDPOINT=")
			refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": ""}), "DISPATCH_DECISION_MODEL_ENDPOINT is required")
		},
		"DISPATCH_DECISION_MODEL_TOKEN_FILE": func(t *testing.T) {
			// A path, read on each call, not at boot: a file that is not there yet boots.
			missing := filepath.Join(t.TempDir(), "decision-token")
			if boot := resolveWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": " " + missing + " "})); boot.Decision.TokenFile != missing {
				t.Errorf("TokenFile = %q, want %q", boot.Decision.TokenFile, missing)
			}
			refusedWith(t, decisionEnvironment(map[string]string{"DISPATCH_DECISION_MODEL_TOKEN_FILE": ""}), "DISPATCH_DECISION_MODEL_TOKEN_FILE is required")
		},
		"DISPATCH_WEB_DIST": func(t *testing.T) {
			if dir, err := defaultWebDistDir(resolveWith(t, map[string]string{"DISPATCH_WEB_DIST": "/srv/dispatch/dist"}).WebDist); err != nil || dir != "/srv/dispatch/dist" {
				t.Errorf("web dist = %q, %v", dir, err)
			}
		},
		"DISPATCH_RUM_APPLICATION_ID":     rumSettingReachesShell("DISPATCH_RUM_APPLICATION_ID", "applicationId"),
		"DISPATCH_RUM_CLIENT_TOKEN":       rumSettingReachesShell("DISPATCH_RUM_CLIENT_TOKEN", "clientToken"),
		"DISPATCH_RUM_SITE":               rumSiteReachesIntake,
		"DISPATCH_RUM_ENV":                rumSettingReachesShell("DISPATCH_RUM_ENV", "env"),
		"DISPATCH_TEST_RUM_INTAKE_ORIGIN": rumTestOriginReachesOnlyTheForward,
		"DISPATCH_API_V1_END": func(t *testing.T) {
			// The instant as time.RFC3339 reads it, its offset kept and whitespace at either end
			// ignored; unset or empty, /api/v1 has no end.
			want := time.Date(2027, time.January, 1, 9, 0, 0, 0, time.FixedZone("", 9*60*60))
			boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": " 2027-01-01T09:00:00+09:00 "})
			if _, offset := boot.APIV1End.Zone(); !boot.APIV1End.Equal(want) || offset != 9*60*60 {
				t.Errorf("APIV1End = %v (offset %ds), want %v", boot.APIV1End, offset, want)
			}
			for _, unset := range []string{"", " "} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": unset}); !boot.APIV1End.IsZero() {
					t.Errorf("DISPATCH_API_V1_END=%q: APIV1End = %v, want no end", unset, boot.APIV1End)
				}
			}
			// A value time.RFC3339 does not read refuses the boot, a date alone and a time with no
			// offset among them, rather than serve /api/v1 past an end the deployment set.
			for _, invalid := range []string{"2027-01-01", "2027-01-01T00:00:00", "next year"} {
				refusedWith(t, map[string]string{"DISPATCH_API_V1_END": invalid}, fmt.Sprintf("DISPATCH_API_V1_END=%q is not an RFC 3339 time", invalid))
			}
			// The router main serves holds the /api/v1 paths to it: with the end a day ahead an
			// unknown path's 404 carries Sunset naming it, and with it a day back the path is 410.
			unknownPathUnder := func(end time.Time) *httptest.ResponseRecorder {
				boot := resolveWith(t, map[string]string{"DISPATCH_API_V1_END": end.Format(time.RFC3339)})
				response := httptest.NewRecorder()
				routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/no-such-route", nil))
				return response
			}
			ahead := time.Now().Add(24 * time.Hour).Truncate(time.Second)
			if response := unknownPathUnder(ahead); response.Code != http.StatusNotFound || response.Header().Get("Sunset") != ahead.UTC().Format(http.TimeFormat) {
				t.Errorf("the end a day ahead: GET /api/v1/no-such-route answered %d with Sunset %q, want 404 with %q", response.Code, response.Header().Get("Sunset"), ahead.UTC().Format(http.TimeFormat))
			}
			if response := unknownPathUnder(time.Now().Add(-24 * time.Hour)); response.Code != http.StatusGone || errorCode(response) != "API_V1_ENDED" {
				t.Errorf("the end a day back: GET /api/v1/no-such-route answered %d %s, want 410 API_V1_ENDED", response.Code, response.Body.String())
			}
		},
		"DISPATCH_FILE_STORE_BUCKET": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": " example-files-bucket "}); boot.FileStoreBucket != "example-files-bucket" {
				t.Errorf("FileStoreBucket = %q, want the trimmed bucket name", boot.FileStoreBucket)
			}
			// Unset, the store is a nil interface: every upload keeps its bytes in Postgres.
			if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": ""})); err != nil || store != nil {
				t.Errorf("openFileStore with no bucket = %v, %v, want nil, nil", store, err)
			}
			// gs:// is read by files.Open, the one place the server and backfill-files choose their
			// store: a value that names no Cloud Storage bucket refuses the boot, with no store.
			if store, err := openFileStore(context.Background(), resolveWith(t, map[string]string{"DISPATCH_FILE_STORE_BUCKET": "gs://Example_Files"})); err == nil || store != nil || !strings.Contains(err.Error(), "not a Cloud Storage bucket name") {
				t.Errorf("openFileStore with gs://Example_Files = %v, %v, want nil and a refusal of the bucket name", store, err)
			}
			// backfill-files reads it too, trimmed, and refuses to run without it before it opens the
			// database.
			var stdout, stderr bytes.Buffer
			if code := runSubcommand(context.Background(), []string{"backfill-files"}, envGetter(map[string]string{"DISPATCH_FILE_STORE_BUCKET": " "}), &stdout, &stderr); code != 1 || !strings.Contains(stdout.String()+stderr.String(), "DISPATCH_FILE_STORE_BUCKET") {
				t.Errorf("backfill-files with no bucket: exit %d, output %q, want a refusal naming DISPATCH_FILE_STORE_BUCKET", code, stdout.String()+stderr.String())
			}
		},
		"DISPATCH_DEV_SIGNIN": func(t *testing.T) {
			if boot, err := resolveBootConfig(devSignInEnvironment(nil)); err != nil || !boot.DevSignIn {
				t.Errorf("DISPATCH_DEV_SIGNIN=1: DevSignIn %t, %v", boot.DevSignIn, err)
			}
			refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN": "yes"}, "DISPATCH_DEV_SIGNIN")
			// The route the flag mounts: a sign-in as any email sets its session cookie, and
			// without the flag the route is not there.
			t.Run("router", func(t *testing.T) {
				for value, want := range map[string]int{"1": http.StatusFound, "": http.StatusNotFound} {
					boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": value}))
					if err != nil {
						t.Fatal(err)
					}
					response := devSignIn(t, boot, "alice@example.com")
					cookieSet := sessionCookieSet(response)
					if response.Code != want || cookieSet != (want == http.StatusFound) {
						t.Errorf("DISPATCH_DEV_SIGNIN=%q: dev sign-in answered %d %s (session cookie set: %t), want %d", value, response.Code, response.Body.String(), cookieSet, want)
					}
				}
			})
		},
		"DISPATCH_DEV_SIGNIN_SHARED_KEY": func(t *testing.T) {
			// Without dev sign-in nothing would sign with it, so a boot that sets it is refused.
			refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": "harness-secret"}, "DISPATCH_DEV_SIGNIN_SHARED_KEY")
			// The key set one dev-sign-in process signs cookies with, each in a data dir of its own:
			// always one key, so the registry of live server processes compares one fingerprint.
			devKey := func(t *testing.T, shared string) auth.SigningKeys {
				t.Helper()
				boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": shared}))
				if err != nil {
					t.Fatalf("dev sign-in with DISPATCH_DEV_SIGNIN_SHARED_KEY=%q: %v", shared, err)
				}
				keys, err := sessionSigningKey(boot, t.TempDir())
				if err != nil || len(keys.Fingerprints()) != 1 {
					t.Fatalf("DISPATCH_DEV_SIGNIN_SHARED_KEY=%q: %d keys, %v; want one", shared, len(keys.Fingerprints()), err)
				}
				return keys
			}
			cookieOf := func(t *testing.T, login string, keys auth.SigningKeys) string {
				t.Helper()
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, 0, keys, false))
				if err != nil {
					t.Fatal(err)
				}
				return cookie.Value
			}
			// Two processes of one harness: a session minted on A authenticates on B.
			a, b := devKey(t, "harness-secret"), devKey(t, "harness-secret")
			if session, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), b); !ok || session.Login != "alice@example.com" {
				t.Errorf("a cookie process A minted verified on process B as %#v, %t; want alice@example.com", session, ok)
			}
			// The value is never the key itself: a production DISPATCH_SIGNING_KEY pasted here mints
			// nothing its own server accepts, and that server's cookies sign no one in here.
			production := auth.SingleSigningKey("harness-secret")
			if slices.Equal(a.Fingerprints(), production.Fingerprints()) {
				t.Error("dev sign-in signs with DISPATCH_DEV_SIGNIN_SHARED_KEY's own value")
			}
			if _, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), production); ok {
				t.Error("a production server keyed with the shared value accepted a dev sign-in cookie")
			}
			if _, ok := auth.VerifySession(cookieOf(t, "alice@example.com", production), a); ok {
				t.Error("a dev-sign-in process accepted a cookie signed with the shared value itself")
			}
			// Another harness's value is another key, and with none each process keeps its own.
			if slices.Equal(devKey(t, "another-harness").Fingerprints(), a.Fingerprints()) {
				t.Error("two shared values derived one key")
			}
			if slices.Equal(devKey(t, "").Fingerprints(), devKey(t, "").Fingerprints()) {
				t.Error("two dev-sign-in processes with no shared value signed with one key")
			}
		},
		"DISPATCH_DEV_EMBEDDER": func(t *testing.T) {
			// Its reader: the embedder newEmbedder builds, which calls nothing and names itself.
			boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}))
			if err != nil {
				t.Fatalf("DISPATCH_DEV_EMBEDDER=1 under dev sign-in: %v", err)
			}
			embedder, err := newEmbedder(context.Background(), boot.Embedder)
			if err != nil || embedder == nil || embedder.Identity() != embed.NewDev().Identity() {
				t.Fatalf("newEmbedder = %v, %v, want the dev embedder", embedder, err)
			}
			refusedWith(t, map[string]string{"DISPATCH_DEV_EMBEDDER": "1"}, "DISPATCH_DEV_EMBEDDER is read only with DISPATCH_DEV_SIGNIN=1")
		},
		"DISPATCH_TEST_HOOKS": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.TestHooksEnabled {
				t.Error("DISPATCH_TEST_HOOKS=1: hooks off")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "true"}); boot.TestHooksEnabled {
				t.Error("DISPATCH_TEST_HOOKS=true: hooks on, want only 1 to mount them")
			}
			// The routes the flag mounts: the e2e harness's hooks that close every open live socket, as
			// a restart (1012) or the socket's age (4001) does.
			t.Run("router", func(t *testing.T) {
				for _, hook := range []string{"/api/v1/live/_test/disconnect", "/api/v1/live/_test/rotate"} {
					for value, want := range map[string]int{"1": http.StatusOK, "": http.StatusNotFound} {
						request := signedIn(t, httptest.NewRequest(http.MethodPost, hook, nil), "alice")
						request.Header.Set("Sec-Fetch-Site", "same-origin")
						response := httptest.NewRecorder()
						routerFor(t, resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": value}), routes.AppContextOptions{}).ServeHTTP(response, request)
						if response.Code != want {
							t.Errorf("DISPATCH_TEST_HOOKS=%q: POST %s answered %d %s, want %d", value, hook, response.Code, response.Body.String(), want)
						}
					}
				}
			})
		},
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
		"DISPATCH_TEST_ROUTE_ROSTER_TTL": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.RouteRosterTTL != 0 {
				t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL unset: RouteRosterTTL = %v, want 0 (the server's own five seconds)", boot.RouteRosterTTL)
			}
			const longTTL = time.Minute
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":            "1",
				"DISPATCH_TEST_ROUTE_ROSTER_TTL": longTTL.String(),
			})
			if boot.RouteRosterTTL != longTTL {
				t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: RouteRosterTTL = %v, want %v", boot.RouteRosterTTL, longTTL)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.RouteRosterTTL != longTTL {
				t.Errorf("DISPATCH_TEST_ROUTE_ROSTER_TTL: the router is handed RouteRosterTTL = %v, want %v", options.RouteRosterTTL, longTTL)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROUTE_ROSTER_TTL": invalid},
					fmt.Sprintf("DISPATCH_TEST_ROUTE_ROSTER_TTL=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_ROUTE_ROSTER_TTL": "1m"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.ListenerTakeoverWindow != 0 {
				t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW unset: ListenerTakeoverWindow = %v, want 0 (the server's own twelve seconds)", boot.ListenerTakeoverWindow)
			}
			const shortWindow = time.Second
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":                    "1",
				"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": shortWindow.String(),
			})
			if boot.ListenerTakeoverWindow != shortWindow {
				t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: ListenerTakeoverWindow = %v, want %v", boot.ListenerTakeoverWindow, shortWindow)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.ListenerTakeoverWindow != shortWindow {
				t.Errorf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW: the router is handed ListenerTakeoverWindow = %v, want %v", options.ListenerTakeoverWindow, shortWindow)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": invalid},
					fmt.Sprintf("DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_HORIZON_STALL_AFTER": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.HorizonStallAfter != 0 {
				t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER unset: HorizonStallAfter = %v, want 0 (the horizon's own horizonStallAfter, five seconds)", boot.HorizonStallAfter)
			}
			const quick = 250 * time.Millisecond
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":               "1",
				"DISPATCH_TEST_HORIZON_STALL_AFTER": quick.String(),
			})
			if boot.HorizonStallAfter != quick {
				t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: HorizonStallAfter = %v, want %v", boot.HorizonStallAfter, quick)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonStallAfter != quick {
				t.Errorf("DISPATCH_TEST_HORIZON_STALL_AFTER: the router is handed HorizonStallAfter = %v, want %v", options.HorizonStallAfter, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_STALL_AFTER": invalid},
					fmt.Sprintf("DISPATCH_TEST_HORIZON_STALL_AFTER=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_STALL_AFTER": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_HORIZON_WARN_EVERY": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.HorizonWarnEvery != 0 {
				t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY unset: HorizonWarnEvery = %v, want 0 (the horizon's own horizonWarnEvery, thirty seconds)", boot.HorizonWarnEvery)
			}
			const quick = 250 * time.Millisecond
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":              "1",
				"DISPATCH_TEST_HORIZON_WARN_EVERY": quick.String(),
			})
			if boot.HorizonWarnEvery != quick {
				t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: HorizonWarnEvery = %v, want %v", boot.HorizonWarnEvery, quick)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); options.HorizonWarnEvery != quick {
				t.Errorf("DISPATCH_TEST_HORIZON_WARN_EVERY: the router is handed HorizonWarnEvery = %v, want %v", options.HorizonWarnEvery, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HORIZON_WARN_EVERY": invalid},
					fmt.Sprintf("DISPATCH_TEST_HORIZON_WARN_EVERY=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HORIZON_WARN_EVERY": "250ms"}, "DISPATCH_TEST_HOOKS=1 required")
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
		"DISPATCH_TEST_RECONCILE_AT_START": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "1"}); !boot.ReconcileAtStart {
				t.Error("DISPATCH_TEST_RECONCILE_AT_START=1: ReconcileAtStart false")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_RECONCILE_AT_START": "true"}); boot.ReconcileAtStart {
				t.Error("DISPATCH_TEST_RECONCILE_AT_START=true: ReconcileAtStart true, want only 1 to set it")
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_RECONCILE_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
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
		"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.ArchitectureImportAtStart {
				t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START unset: ArchitectureImportAtStart true")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}); !boot.ArchitectureImportAtStart {
				t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1: ArchitectureImportAtStart false")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "true"}); boot.ArchitectureImportAtStart {
				t.Error("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=true: ArchitectureImportAtStart true, want only 1 to set it")
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}, "DISPATCH_TEST_HOOKS=1 required")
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
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.MaintenanceSweepInterval != 0 {
				t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL unset: MaintenanceSweepInterval = %v, want 0 (api.MaintenanceSweepInterval's minute)", boot.MaintenanceSweepInterval)
			}
			const quick = 2 * time.Second
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":                      "1",
				"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": quick.String(),
			})
			if boot.MaintenanceSweepInterval != quick {
				t.Errorf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL: MaintenanceSweepInterval = %v, want %v", boot.MaintenanceSweepInterval, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": invalid},
					fmt.Sprintf("DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_PROCESS_HEARTBEAT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.ProcessHeartbeat != 0 {
				t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT unset: ProcessHeartbeat = %v, want 0 (processes.HeartbeatInterval's five seconds)", boot.ProcessHeartbeat)
			}
			const quick = 500 * time.Millisecond
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":             "1",
				"DISPATCH_TEST_PROCESS_HEARTBEAT": quick.String(),
			})
			if boot.ProcessHeartbeat != quick {
				t.Errorf("DISPATCH_TEST_PROCESS_HEARTBEAT: ProcessHeartbeat = %v, want %v", boot.ProcessHeartbeat, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_PROCESS_HEARTBEAT": invalid},
					fmt.Sprintf("DISPATCH_TEST_PROCESS_HEARTBEAT=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_CEILING": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.AgentCeiling != 0 {
				t.Errorf("unset: AgentCeiling = %d, want 0 (the ceiling the container gives)", boot.AgentCeiling)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CEILING": " 1048576 "}); boot.AgentCeiling != 1<<20 {
				t.Errorf("DISPATCH_TEST_AGENT_CEILING=1048576: AgentCeiling = %d", boot.AgentCeiling)
			}
			for _, invalid := range []string{"1MiB", "-1", "0"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CEILING": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_CEILING=%q (expected a positive whole number of bytes)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_CEILING": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_GOMEMLIMIT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.AgentLimit != 0 {
				t.Errorf("unset: AgentLimit = %d, want 0 (the GOMEMLIMIT the ceiling gives)", boot.AgentLimit)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GOMEMLIMIT": " 2097152 "}); boot.AgentLimit != 2<<20 {
				t.Errorf("DISPATCH_TEST_AGENT_GOMEMLIMIT=2097152: AgentLimit = %d", boot.AgentLimit)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GOMEMLIMIT": "0"},
				`DISPATCH_TEST_AGENT_GOMEMLIMIT="0" (expected a positive whole number of bytes)`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_GOMEMLIMIT": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_HOOKS": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_HOOKS": "1"}); !boot.AgentHooks {
				t.Error("DISPATCH_TEST_AGENT_HOOKS=1: the agent's hooks are off")
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Loop: true}); !slices.Contains(env, "DISPATCH_TEST_AGENT_HOOKS=1") {
				t.Errorf("the agent's environment with its hooks on is %v, want DISPATCH_TEST_AGENT_HOOKS=1", env)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_HOOKS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_CALL_HOOK": func(t *testing.T) {
			for raw, want := range map[string][]api.AgentCallRule{
				" panic GET /api/v1/search ":   {{Route: "GET /api/v1/search", Panic: true}},
				"hold 20s POST /api/v1/issues": {{Route: "POST /api/v1/issues", Hold: 20 * time.Second}},
				"hold 20s PATCH /api/v1/issues/A-3; after 1m PATCH /api/v1/issues/A-5": {
					{Route: "PATCH /api/v1/issues/A-3", Hold: 20 * time.Second},
					{Route: "PATCH /api/v1/issues/A-5", Hold: time.Minute, After: true},
				},
			} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CALL_HOOK": raw}); !slices.Equal(boot.AgentCallHook.Rules, want) {
					t.Errorf("DISPATCH_TEST_AGENT_CALL_HOOK=%q: AgentCallHook = %+v, want %+v", raw, boot.AgentCallHook.Rules, want)
				}
			}
			for _, invalid := range []string{"panic /api/v1/search", "hold soon GET /api/v1/search", "hold 1s get /api/v1/search", "sleep GET /x",
				"hold 1s GET /x;", "after GET /x"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_CALL_HOOK": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_CALL_HOOK=%q", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_CALL_HOOK": "panic GET /x"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_SLOTS": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_SLOTS": " 17 "}); boot.AgentSlots != 17 {
				t.Errorf("DISPATCH_TEST_AGENT_SLOTS=17: AgentSlots = %d", boot.AgentSlots)
			}
			for _, invalid := range []string{"0", "65", "many"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_SLOTS": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_SLOTS=%q (expected a whole number of runs from 1 to 64)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_SLOTS": "2"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_PROCS": func(t *testing.T) {
			// The server reads the agent's CPUs under its test hooks and starts the agent with them
			// as its GOMAXPROCS; unset, the agent gets as many as the server schedules on, 4 at most.
			if boot := resolveWith(t, map[string]string{}); boot.AgentProcs != 0 {
				t.Errorf("unset: AgentProcs = %d, want 0 (the CPUs the server gives its agent)", boot.AgentProcs)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_PROCS": " 1 "})
			if boot.AgentProcs != 1 {
				t.Errorf("DISPATCH_TEST_AGENT_PROCS=1: AgentProcs = %d", boot.AgentProcs)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Procs: boot.AgentProcs}); !slices.Contains(env, "GOMAXPROCS=1") {
				t.Errorf("the agent's environment with DISPATCH_TEST_AGENT_PROCS=1 is %v, want GOMAXPROCS=1", env)
			}
			unset := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{})
			if at := slices.IndexFunc(unset, func(entry string) bool { return strings.HasPrefix(entry, "GOMAXPROCS=") }); at < 0 {
				t.Errorf("unset: the agent's environment is %v, want a GOMAXPROCS", unset)
			} else if procs, err := strconv.Atoi(strings.TrimPrefix(unset[at], "GOMAXPROCS=")); err != nil || procs < 1 || procs > agentMaxProcs {
				t.Errorf("unset: the agent's environment holds %s, want 1 to %d", unset[at], agentMaxProcs)
			}
			for _, invalid := range []string{"0", "5", "a quarter"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_PROCS": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_PROCS=%q (expected a whole number of CPUs from 1 to %d)", invalid, agentMaxProcs))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_PROCS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_GROW_AFTER": func(t *testing.T) {
			// The server hands the wait on to its agent, and the agent refuses a value that is no
			// positive Go duration before it calls anything.
			if boot := resolveWith(t, map[string]string{}); boot.AgentGrowAfter != 0 {
				t.Errorf("unset: AgentGrowAfter = %v, want 0 (the agent allocates for its runs alone)", boot.AgentGrowAfter)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GROW_AFTER": " 5s "})
			if boot.AgentGrowAfter != 5*time.Second {
				t.Errorf("DISPATCH_TEST_AGENT_GROW_AFTER=5s: AgentGrowAfter = %v", boot.AgentGrowAfter)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{GrowAfter: boot.AgentGrowAfter}); !slices.Contains(env, "DISPATCH_TEST_AGENT_GROW_AFTER=5s") {
				t.Errorf("the agent's environment is %v, want DISPATCH_TEST_AGENT_GROW_AFTER=5s", env)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "DISPATCH_TEST_AGENT_GROW_AFTER=") }) {
				t.Errorf("unset: the agent's environment is %v, want no DISPATCH_TEST_AGENT_GROW_AFTER", env)
			}
			for _, invalid := range []string{"soon", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_GROW_AFTER": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_GROW_AFTER=%q (expected a positive Go duration)", invalid))
				var stderr bytes.Buffer
				values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_TEST_AGENT_GROW_AFTER": invalid})
				if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
					!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_TEST_AGENT_GROW_AFTER=%q", invalid)) {
					t.Errorf("the agent with DISPATCH_TEST_AGENT_GROW_AFTER=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_GROW_AFTER": "5s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_AGENT_NOW": func(t *testing.T) {
			// The server hands the time on to its agent, whose runs tell their model it as the time
			// now (going/agent's tests hold that), and the agent refuses a value that is no RFC 3339
			// time before it calls anything. Without the test hooks the server refuses to start.
			if boot := resolveWith(t, map[string]string{}); !boot.AgentNow.IsZero() {
				t.Errorf("unset: AgentNow = %v, want zero (the agent's runs read the clock)", boot.AgentNow)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_NOW": " 2026-11-18T12:00:00Z "})
			if want := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC); !boot.AgentNow.Equal(want) {
				t.Errorf("DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z: AgentNow = %v, want %v", boot.AgentNow, want)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{Now: boot.AgentNow}); !slices.Contains(env, "DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z") {
				t.Errorf("the agent's environment is %v, want DISPATCH_TEST_AGENT_NOW=2026-11-18T12:00:00Z", env)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "DISPATCH_TEST_AGENT_NOW=") }) {
				t.Errorf("unset: the agent's environment is %v, want no DISPATCH_TEST_AGENT_NOW", env)
			}
			for _, invalid := range []string{"2026-11-18", "noon", "2026-11-18 12:00:00Z", "2026-11-18T12:00:00"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_AGENT_NOW": invalid},
					fmt.Sprintf("DISPATCH_TEST_AGENT_NOW=%q (expected an RFC 3339 time", invalid))
				var stderr bytes.Buffer
				values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_TEST_AGENT_NOW": invalid})
				if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
					!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_TEST_AGENT_NOW=%q", invalid)) {
					t.Errorf("the agent with DISPATCH_TEST_AGENT_NOW=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_AGENT_NOW": "2026-11-18T12:00:00Z"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_SERVER_HEAP": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.ServerHeap != 0 {
				t.Errorf("unset: ServerHeap = %d, want 0 (the server holds no heap for a test)", boot.ServerHeap)
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SERVER_HEAP": " 1048576 "}); boot.ServerHeap != 1<<20 {
				t.Errorf("DISPATCH_TEST_SERVER_HEAP=1048576: ServerHeap = %d", boot.ServerHeap)
			}
			for _, invalid := range []string{"1MiB", "-1", "0"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SERVER_HEAP": invalid},
					fmt.Sprintf("DISPATCH_TEST_SERVER_HEAP=%q (expected a positive whole number of bytes)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_SERVER_HEAP": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_KEEP_CLOSED_ROOMS": func(t *testing.T) {
			// The reader is the server's handler (plantLeaks): with the hook on, a document socket
			// that has closed leaves its room's document kept, and no other request keeps one.
			database := storetest.Open(t)
			kept := func() int {
				closedRoomDocuments.Lock()
				defer closedRoomDocuments.Unlock()
				return len(closedRoomDocuments.documents)
			}
			served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			const socket = "/ws/doc/0199e2a0-3333-7000-8000-000000000001"
			for _, row := range []struct {
				value, path string
				want        int
			}{{"", socket, 0}, {"true", socket, 0}, {"1", "/api/v1/issues", 0}, {"1", socket, 1}} {
				before := kept()
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_KEEP_CLOSED_ROOMS": row.value})
				if boot.KeepClosedRooms != (row.value == "1") {
					t.Errorf("DISPATCH_TEST_KEEP_CLOSED_ROOMS=%q: KeepClosedRooms = %v, want only 1 to set it", row.value, boot.KeepClosedRooms)
				}
				plantLeaks(served, boot, database).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, row.path, nil))
				if got := kept() - before; got != row.want {
					t.Errorf("DISPATCH_TEST_KEEP_CLOSED_ROOMS=%q: GET %s kept %d documents, want %d", row.value, row.path, got, row.want)
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_KEEP_CLOSED_ROOMS": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": func(t *testing.T) {
			// The reader is the server's handler (plantLeaks): with the hook on, every request stores
			// one more megabyte.
			stored := func() int {
				requestMegabytes.Lock()
				defer requestMegabytes.Unlock()
				return len(requestMegabytes.stored)
			}
			served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
			for _, row := range []struct {
				value string
				want  int
			}{{"", 0}, {"true", 0}, {"1", 2}} {
				before := stored()
				boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": row.value})
				if boot.KeepRequestMegabytes != (row.value == "1") {
					t.Errorf("DISPATCH_TEST_KEEP_REQUEST_MEGABYTES=%q: KeepRequestMegabytes = %v, want only 1 to set it", row.value, boot.KeepRequestMegabytes)
				}
				handler := plantLeaks(served, boot, nil)
				for _, path := range []string{"/healthz", "/api/v1/issues"} {
					handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
				}
				if got := stored() - before; got != row.want {
					t.Errorf("DISPATCH_TEST_KEEP_REQUEST_MEGABYTES=%q: two requests stored %d megabytes, want %d", row.value, got, row.want)
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_KEEP_REQUEST_MEGABYTES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_AGENT_SLOTS": func(t *testing.T) {
			// The server names the agent's slots in its environment, and the agent refuses a count
			// that is no whole number from 1 to 64 before it calls anything.
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentMemory{Slots: 5}, "", agentTestHooks{}); !slices.Contains(env, "DISPATCH_AGENT_SLOTS=5") {
				t.Errorf("the agent's environment is %v, want DISPATCH_AGENT_SLOTS=5", env)
			}
			for _, invalid := range []string{"0", "65"} {
				var stderr bytes.Buffer
				values := envGetter(map[string]string{"DISPATCH_AGENT_SOCKET": "agent.sock", "DISPATCH_AGENT_SLOTS": invalid})
				if code := runAgent(context.Background(), values, bytes.NewReader(make([]byte, agentwire.SecretSize)), &stderr); code != 1 ||
					!strings.Contains(stderr.String(), fmt.Sprintf("DISPATCH_AGENT_SLOTS=%q", invalid)) {
					t.Errorf("DISPATCH_AGENT_SLOTS=%s: exit %d, stderr %q; want 1, naming it", invalid, code, stderr.String())
				}
			}
		},
		"SSL_CERT_FILE": func(t *testing.T) {
			// The trust the server reads its model service's certificate by is handed on to the
			// agent process, which calls the same service.
			bundle := filepath.Join(t.TempDir(), "roots.pem")
			if boot := resolveWith(t, map[string]string{"SSL_CERT_FILE": " " + bundle + " "}); boot.TrustFile != bundle {
				t.Errorf("TrustFile = %q, want %q", boot.TrustFile, bundle)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), bundle, agentTestHooks{}); !slices.Contains(env, "SSL_CERT_FILE="+bundle) {
				t.Errorf("the agent's environment is %v, want SSL_CERT_FILE=%s", env, bundle)
			}
			if env := agentEnvironment(answererConfig{}, "agent.sock", agentLimits(0), "", agentTestHooks{}); slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "SSL_CERT_FILE=") }) {
				t.Errorf("unset: the agent's environment is %v, want no SSL_CERT_FILE", env)
			}
		},
		"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.SearchFillReadTimeout != 0 {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT unset: SearchFillReadTimeout = %v, want 0 (searchFillBounds' client deadline, four seconds past the statement timeout)", boot.SearchFillReadTimeout)
			}
			boot := resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":                    "1",
				"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
			})
			if boot.SearchFillReadTimeout != stagedPastTheRun {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT: SearchFillReadTimeout = %v, want %v", boot.SearchFillReadTimeout, stagedPastTheRun)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			// The floor: a deadline that is not past the statement timeout the lock timeout gives
			// (searchFillBounds) would end a read before Postgres's own timeouts could.
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "6s"},
				`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="6s" (expected longer than 6s`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1.5s"},
				`DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT="1.5s" (expected longer than 1.5s`)
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms", "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "2s"}); boot.SearchFillReadTimeout != 2*time.Second {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=2s past a 1.5s statement timeout: SearchFillReadTimeout = %v, want 2s", boot.SearchFillReadTimeout)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.CoverageFillTimeout != 0 {
				t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT unset: CoverageFillTimeout = %v, want 0 (embedqueue's own)", boot.CoverageFillTimeout)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"})
			if boot.CoverageFillTimeout != time.Second {
				t.Errorf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT: CoverageFillTimeout = %v, want 1s", boot.CoverageFillTimeout)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_TIMEOUT": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_COVERAGE_FILL_BACKOFF": func(t *testing.T) {
			const name = "DISPATCH_TEST_COVERAGE_FILL_BACKOFF"
			t.Run("unset", func(t *testing.T) {
				if boot := resolveWith(t, nil); boot.CoverageFillBackoff != 0 {
					t.Errorf("%s unset: CoverageFillBackoff = %v, want 0 (embedqueue's own)", name, boot.CoverageFillBackoff)
				}
			})
			for _, want := range []time.Duration{100 * time.Millisecond, 10 * time.Second} {
				t.Run(want.String(), func(t *testing.T) {
					boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
					if boot.CoverageFillBackoff != want {
						t.Errorf("%s: CoverageFillBackoff = %v, want %v", name, boot.CoverageFillBackoff, want)
					}
				})
			}
			t.Run("without_hooks", func(t *testing.T) {
				refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
			})
			t.Run("above_maximum", func(t *testing.T) {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
					name+`="11s" (expected at most 10s`)
			})
			t.Run("nonpositive", func(t *testing.T) {
				for _, invalid := range []string{"0s", "-1s"} {
					refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
						fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
				}
			})
		},
		"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.CoverageStatementTimeout != 0 {
				t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT unset: CoverageStatementTimeout = %v, want 0 (embedqueue's 10 s)", boot.CoverageStatementTimeout)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"})
			if boot.CoverageStatementTimeout != 200*time.Millisecond {
				t.Errorf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT: CoverageStatementTimeout = %v, want 200ms", boot.CoverageStatementTimeout)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT": "200ms"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.CoverageFillFailures != 0 {
				t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES unset: CoverageFillFailures = %d, want 0", boot.CoverageFillFailures)
			}
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": "2"})
			if boot.CoverageFillFailures != 2 {
				t.Errorf("DISPATCH_TEST_COVERAGE_FILL_FAILURES: CoverageFillFailures = %d, want 2", boot.CoverageFillFailures)
			}
			for _, invalid := range []string{"two", "-1", "0", "1.5"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_COVERAGE_FILL_FAILURES": invalid},
					fmt.Sprintf("DISPATCH_TEST_COVERAGE_FILL_FAILURES=%q (expected a positive integer)", invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_COVERAGE_FILL_FAILURES": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": func(t *testing.T) {
			boot := resolveWith(t, map[string]string{})
			if boot.SearchFillLockTimeout != 0 {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: SearchFillLockTimeout = %v, want 0 (searchFillTableLockTimeout's five seconds)", boot.SearchFillLockTimeout)
			}
			if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: 5 * time.Second, statement: 6 * time.Second, client: 10 * time.Second}); got != want {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT unset: the reads' bounds are %+v, want a deployment's %+v", got, want)
			}
			const quick = 500 * time.Millisecond
			boot = resolveWith(t, map[string]string{
				"DISPATCH_TEST_HOOKS":                    "1",
				"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quick.String(),
			})
			if got, want := searchFillBounds(boot.SearchFillLockTimeout), (searchFillReadBounds{lock: quick, statement: quick + time.Second, client: quick + 5*time.Second}); got != want {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%s: the reads' bounds are %+v, want %+v", quick, got, want)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			// The floor: a millisecond is taken, and anything shorter would reach Postgres as 0ms,
			// no lock timeout at all.
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "1ms"}); boot.SearchFillLockTimeout != time.Millisecond {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=1ms: SearchFillLockTimeout = %v, want 1ms", boot.SearchFillLockTimeout)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "999us"},
				`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT="999us" (expected at least 1ms`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": func(t *testing.T) {
			const name = "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY"
			if boot := resolveWith(t, nil); boot.SearchFillStandbyRetry != 0 {
				t.Errorf("%s unset: SearchFillStandbyRetry = %v, want 0 (the default interval)", name, boot.SearchFillStandbyRetry)
			}
			for _, want := range []time.Duration{500 * time.Millisecond, 10 * time.Second} {
				if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.SearchFillStandbyRetry != want {
					t.Errorf("%s=%s: SearchFillStandbyRetry = %v, want %v", name, want, boot.SearchFillStandbyRetry, want)
				}
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
					fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "11s"},
				name+`="11s" (expected at most 10s`)
			refusedWith(t, map[string]string{name: "500ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		},
		"DISPATCH_TEST_HTTP_DRAIN": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.HTTPDrain != 0 {
				t.Errorf("DISPATCH_TEST_HTTP_DRAIN unset: HTTPDrain = %v, want 0 (httpDrainBeforeDocuments' eleven seconds)", boot.HTTPDrain)
			}
			const quick = 2 * time.Second
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": quick.String()}); boot.HTTPDrain != quick {
				t.Errorf("DISPATCH_TEST_HTTP_DRAIN: HTTPDrain = %v, want %v", boot.HTTPDrain, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": invalid},
					fmt.Sprintf("DISPATCH_TEST_HTTP_DRAIN=%q (expected a positive Go duration)", invalid))
			}
			// The ceiling: a deployment's drain is allowed, but a longer drain would let the
			// document service's budget run past the serving exit deadline.
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11s"}); boot.HTTPDrain != 11*time.Second {
				t.Errorf("DISPATCH_TEST_HTTP_DRAIN=11s: HTTPDrain = %v, want 11s", boot.HTTPDrain)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HTTP_DRAIN": "11.001s"},
				`DISPATCH_TEST_HTTP_DRAIN="11.001s" (expected at most 11s`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_HTTP_DRAIN": "2s"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": func(t *testing.T) {
			production := silenceBounds{clock: clock.Real(), probeTimeout: store.HealthProbeTimeout, pause: drainPollInterval}
			if boot := resolveWith(t, map[string]string{}); boot.ShutdownProbe != 0 || shutdownProbes(boot.ShutdownProbe) != production {
				t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT unset: ShutdownProbe = %v and the shutdown's probes %+v, want 0 and production's %+v (store.HealthProbeTimeout and drainPollInterval between two, on the wall clock)",
					boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), production)
			}
			const quick = 120 * time.Millisecond
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": quick.String()}); boot.ShutdownProbe != quick ||
				shutdownProbes(boot.ShutdownProbe) != (silenceBounds{clock: clock.Real(), probeTimeout: quick, pause: 15 * time.Millisecond}) {
				t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%s: ShutdownProbe = %v and the shutdown's probes %+v, want %v and a probe of %v with an eighth of it, 15ms, between two, on the wall clock",
					quick, boot.ShutdownProbe, shutdownProbes(boot.ShutdownProbe), quick, quick)
			}
			// shutdownProbes never lengthens the pause past drainPollInterval, even for a probe the
			// boot refuses.
			if got, want := shutdownProbes(4*time.Second), (silenceBounds{clock: clock.Real(), probeTimeout: 4 * time.Second, pause: drainPollInterval}); got != want {
				t.Errorf("a 4s shutdown probe gives the shutdown's probes %+v, want %+v: the pause is never longer than drainPollInterval", got, want)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			// The ceiling: the store's own bound is taken, and anything longer would name a probe
			// the store cuts to its two seconds (store.HealthProbeTimeout).
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2s"}); boot.ShutdownProbe != 2*time.Second {
				t.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=2s: ShutdownProbe = %v, want 2s", boot.ShutdownProbe)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "2.001s"},
				`DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT="2.001s" (expected at most 2s`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT": "120ms"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{}); boot.SearchFillReleaseTimeout != 0 {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT unset: SearchFillReleaseTimeout = %v, want 0 (the fill's hold renewal interval, five seconds)", boot.SearchFillReleaseTimeout)
			}
			const quick = 90 * time.Millisecond
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": quick.String()}); boot.SearchFillReleaseTimeout != quick {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT: SearchFillReleaseTimeout = %v, want %v", boot.SearchFillReleaseTimeout, quick)
			}
			for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": invalid},
					fmt.Sprintf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected a positive Go duration)", invalid))
			}
			// The ceiling: the hold's renewal interval is taken, and anything longer would name a
			// release the fill cuts to that interval (textversions.MaxReleaseTimeout).
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5s"}); boot.SearchFillReleaseTimeout != 5*time.Second {
				t.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=5s: SearchFillReleaseTimeout = %v, want 5s", boot.SearchFillReleaseTimeout)
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "5.001s"},
				`DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT="5.001s" (expected at most 5s`)
			refusedWith(t, map[string]string{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT": "90ms"}, "DISPATCH_TEST_HOOKS=1 required")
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
		"DISPATCH_TEST_OIDC_DISCOVERY_RETRY": func(t *testing.T) {
			const name = "DISPATCH_TEST_OIDC_DISCOVERY_RETRY"
			t.Run("unset", func(t *testing.T) {
				if boot := resolveWith(t, nil); boot.OIDCDiscoveryRetry != 0 {
					t.Errorf("%s unset: OIDCDiscoveryRetry = %v, want 0 (the default waits)", name, boot.OIDCDiscoveryRetry)
				}
			})
			t.Run("accepted", func(t *testing.T) {
				for _, want := range []time.Duration{100 * time.Millisecond, time.Second} {
					if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()}); boot.OIDCDiscoveryRetry != want {
						t.Errorf("%s=%s: OIDCDiscoveryRetry = %v, want %v", name, want, boot.OIDCDiscoveryRetry, want)
					}
				}
			})
			t.Run("requires hooks", func(t *testing.T) {
				refusedWith(t, map[string]string{name: "100ms"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
			})
			t.Run("rejects above bound", func(t *testing.T) {
				refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "2s"},
					name+`="2s" (expected at most 1s,`)
			})
			t.Run("rejects invalid", func(t *testing.T) {
				for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
					refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
						fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
				}
			})
		},
		"DISPATCH_TEST_ROSTER_UNCACHED": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "1"}); !boot.ListenerRosterUncached {
				t.Error("DISPATCH_TEST_ROSTER_UNCACHED=1: ListenerRosterUncached false")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ROSTER_UNCACHED": "true"}); boot.ListenerRosterUncached {
				t.Error("DISPATCH_TEST_ROSTER_UNCACHED=true: ListenerRosterUncached true, want only 1 to set it")
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_ROSTER_UNCACHED": "1"}, "DISPATCH_TEST_HOOKS=1 required")
			// Its reader: two agents lists within the copy's five seconds ask the listener twice
			// with the copy off, once with it on.
			t.Run("router", func(t *testing.T) {
				for value, want := range map[string]int32{"1": 2, "": 1} {
					var calls atomic.Int32
					listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						_, _ = w.Write([]byte("[]"))
					}))
					t.Cleanup(listener.Close)
					router := routerFor(t, resolveWith(t, map[string]string{
						"DISPATCH_TEST_HOOKS":           "1",
						"DISPATCH_TEST_ROSTER_UNCACHED": value,
						"ENVOY_URL":                     listener.URL,
					}), routes.AppContextOptions{Store: storetest.Open(t), Lifetime: t.Context()})
					for range 2 {
						response := httptest.NewRecorder()
						router.ServeHTTP(response, signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil), "alice"))
						if response.Code != http.StatusOK {
							t.Fatalf("DISPATCH_TEST_ROSTER_UNCACHED=%q: GET /api/v1/agents: %d %s", value, response.Code, response.Body.String())
						}
					}
					if got := calls.Load(); got != want {
						t.Errorf("DISPATCH_TEST_ROSTER_UNCACHED=%q: two GET /api/v1/agents called the listener %d times, want %d", value, got, want)
					}
				}
			})
		},
		"DISPATCH_NEW_ISSUE_LABEL": func(t *testing.T) {
			// The label an issue the bar files from a person's typed words carries, trimmed as
			// every other name of the table is, and empty when nothing names one.
			if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_LABEL": " from-the-bar "}); boot.NewIssueLabel != "from-the-bar" {
				t.Errorf("NewIssueLabel = %q", boot.NewIssueLabel)
			}
			if boot := resolveWith(t, map[string]string{}); boot.NewIssueLabel != "" {
				t.Errorf("unset: NewIssueLabel = %q, want the issue to carry no label", boot.NewIssueLabel)
			}
		},
		"DISPATCH_NEW_ISSUE_SESSION": func(t *testing.T) {
			// The session that issue is routed to, with no first message posted on it; unset, the
			// issue is still made, with no route.
			if boot := resolveWith(t, map[string]string{"DISPATCH_NEW_ISSUE_SESSION": " 0199e2a0-1111-7000-8000-000000000001 "}); boot.NewIssueSession != "0199e2a0-1111-7000-8000-000000000001" {
				t.Errorf("NewIssueSession = %q", boot.NewIssueSession)
			}
			if boot := resolveWith(t, map[string]string{}); boot.NewIssueSession != "" {
				t.Errorf("unset: NewIssueSession = %q, want the issue to take no route", boot.NewIssueSession)
			}
		},
		"DISPATCH_SPEC_ROOTS": func(t *testing.T) {
			// The issue keys of the roots of The Spec, trimmed, and empty when nothing names one.
			if boot := resolveWith(t, map[string]string{"DISPATCH_SPEC_ROOTS": " ACME-1 "}); boot.SpecRoots != "ACME-1" {
				t.Errorf("SpecRoots = %q", boot.SpecRoots)
			}
			if boot := resolveWith(t, map[string]string{}); boot.SpecRoots != "" {
				t.Errorf("unset: SpecRoots = %q, want no root named", boot.SpecRoots)
			}
			// Its readers: main builds the form of The Spec from it (api.NewSpecForm) before the boot's
			// restoration, and each backfill command builds one for the service it writes through
			// (gatedDocumentService), so a value that is no issue key refuses each of them.
			documents := docs.New(docs.Deps{Events: events.NewBroker()})
			t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
			refused := map[string]string{"DISPATCH_SPEC_ROOTS": "acme-1"}
			if _, err := api.NewSpecForm(resolveWith(t, refused).SpecRoots, text.Origins{}, documents); err == nil || !strings.Contains(err.Error(), "DISPATCH_SPEC_ROOTS") {
				t.Errorf("DISPATCH_SPEC_ROOTS=acme-1: build the form of The Spec = %v, want a refusal naming DISPATCH_SPEC_ROOTS", err)
			}
			refused["DATABASE_URL"] = storetest.Open(t).Pool.Config().ConnString()
			refused["XDG_CONFIG_HOME"] = t.TempDir()
			for _, backfill := range []string{"backfill-block-ids", "backfill-anchor-blocks"} {
				var stdout, stderr bytes.Buffer
				if code := runSubcommand(context.Background(), []string{backfill}, envGetter(refused), &stdout, &stderr); code != 1 ||
					!strings.Contains(stdout.String(), backfill+": invalid DISPATCH_SPEC_ROOTS") {
					t.Errorf("%s with DISPATCH_SPEC_ROOTS=acme-1: exit %d, stdout %q, want exit 1 and a refusal naming DISPATCH_SPEC_ROOTS", backfill, code, stdout.String())
				}
			}
		},
		"DISPATCH_LEGION_STATUS_SCOPE": func(t *testing.T) {
			// on turns the refusal on and is handed to the router, which passes it to the API's
			// dependencies (routes.BuildAppContext). The router shows no dependencies, so the case
			// checks the hand-off to it, as the DISPATCH_NATS_DISABLED case does. Unset and off
			// leave it off. Any other value refuses the boot and names the value, so a misspelt on
			// never leaves the refusal off in silence.
			boot := resolveWith(t, map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": "on"})
			if !boot.LegionStatusScope {
				t.Error("DISPATCH_LEGION_STATUS_SCOPE=on: LegionStatusScope false")
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); !options.LegionStatusScope {
				t.Error("DISPATCH_LEGION_STATUS_SCOPE=on: the router is handed LegionStatusScope = false, want true")
			}
			for name, overrides := range map[string]map[string]string{
				"unset": {},
				"off":   {"DISPATCH_LEGION_STATUS_SCOPE": "off"},
			} {
				boot := resolveWith(t, overrides)
				if boot.LegionStatusScope {
					t.Errorf("DISPATCH_LEGION_STATUS_SCOPE %s: LegionStatusScope true", name)
				}
				if options := appContextOptions(boot, routes.AppContextOptions{}); options.LegionStatusScope {
					t.Errorf("DISPATCH_LEGION_STATUS_SCOPE %s: the router is handed LegionStatusScope = true, want false", name)
				}
			}
			refusedWith(t, map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": "yes"}, `DISPATCH_LEGION_STATUS_SCOPE="yes"`)
		},
		"DISPATCH_PARENT_STATUS_RULE": func(t *testing.T) {
			// Its reader: R25's fix at boot (api.RunParentStatusFixAtBoot), whose answer is the rule
			// main builds the server with (TestTheServerAnswersOnlyAfterTheParentStatusFix boots the
			// binary with it). Unset or off, the fix answers the rule off and reads nothing, so it is
			// given no database.
			for _, overrides := range []map[string]string{{}, {"DISPATCH_PARENT_STATUS_RULE": "off"}} {
				boot := resolveWith(t, overrides)
				if boot.ParentStatusRule {
					t.Errorf("%v: ParentStatusRule true, want the rule off", overrides)
				}
				if rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{}, nil, boot.ParentStatusRule); err != nil || rule.On() {
					t.Errorf("%v: the boot's fix answered the rule on=%t and %v, want the rule off and no error", overrides, rule.On(), err)
				}
			}
			// On, the fix runs over the database, which holds no issue, and answers the rule on once
			// its record is there.
			boot := resolveWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "on"})
			if !boot.ParentStatusRule {
				t.Error("DISPATCH_PARENT_STATUS_RULE=on: ParentStatusRule false, want the rule on")
			}
			database := storetest.Open(t)
			rule, err := api.RunParentStatusFixAtBoot(t.Context(), api.Deps{Store: database}, storetest.Leases(t, database.Pool), boot.ParentStatusRule)
			if err != nil || !rule.On() {
				t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the boot's fix answered the rule on=%t and %v, want the rule on and no error", rule.On(), err)
			}
			var recorded bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from parent_status_fix)`).Scan(&recorded); err != nil || !recorded {
				t.Errorf("DISPATCH_PARENT_STATUS_RULE=on: the record of the fix is there=%t (%v), want it written", recorded, err)
			}
			refusedWith(t, map[string]string{"DISPATCH_PARENT_STATUS_RULE": "yes"}, `DISPATCH_PARENT_STATUS_RULE="yes"`)
		},
		"DISPATCH_TEST_EMBEDDER_OFF": func(t *testing.T) {
			// Azure's own environment, the one shape that builds an embedder with no AWS SDK and
			// no model service reachable, so the switch is what decides and not the credentials.
			if boot := resolveWith(t, azureEmbedEnvironment(map[string]string{
				"DISPATCH_TEST_HOOKS":        "1",
				"DISPATCH_TEST_EMBEDDER_OFF": "1",
			})); !boot.EmbedderOff {
				t.Error("DISPATCH_TEST_EMBEDDER_OFF=1: EmbedderOff false")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EMBEDDER_OFF": "true"}); boot.EmbedderOff {
				t.Error("DISPATCH_TEST_EMBEDDER_OFF=true: EmbedderOff true, want only 1 to set it")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.EmbedderOff {
				t.Error("unset: EmbedderOff true")
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_EMBEDDER_OFF": "1"}, "DISPATCH_TEST_HOOKS=1 required")
		},
		"DISPATCH_TEST_CREATE_STAGED": func(t *testing.T) {
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "1"}); !boot.CreateStaged {
				t.Error("DISPATCH_TEST_CREATE_STAGED=1: CreateStaged false")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CREATE_STAGED": "true"}); boot.CreateStaged {
				t.Error("DISPATCH_TEST_CREATE_STAGED=true: CreateStaged true, want only 1 to set it")
			}
			if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); boot.CreateStaged {
				t.Error("unset: CreateStaged true")
			}
			refusedWith(t, map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_CREATE_STAGED")
			// Its reader, a process that takes the documents putting the elements its manifest stages
			// into a document that holds none, is TestAProcessCreatesAStagedElementOnlyWhenTold,
			// whose two process boots run beside the package's other tests.
		},
	}
	for _, row := range settings {
		test, ok := cases[row.Name]
		if !ok {
			t.Errorf("%s has no case here: add one that hands it to its reader through the table", row.Name)
			continue
		}
		t.Run(row.Name, test)
		delete(cases, row.Name)
	}
	for name := range cases {
		t.Errorf("a case for %s, which the settings table does not list", name)
	}
}

// ENVOY_NATS_SOCKS5_PROXY reaches the bus's dial through the settings read alone: the connect dials
// the proxy and hands it the NATS server's address. This proxy refuses every request (connection
// refused), so the connect makes the bus's ten attempts a second apart, about ten seconds, and
// fails; every request the proxy received is for 127.0.0.1:1 as an IPv4 address. It is the half of
// TestEverySettingReachesItsReader's case for the setting that dials, through the same
// natsConnect, apart so that it runs beside the other tests: it reads no process environment and
// no log.
func TestTheNATSSOCKS5ProxyCarriesTheConnect(t *testing.T) {
	t.Parallel()
	proxy := testsocks5.StartRefusing(t, 0x05)
	values := map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": proxy.Addr}
	if err := natsConnect(values, localNATS); err == nil {
		t.Errorf("ENVOY_NATS_SOCKS5_PROXY=%s: a connect through a proxy that refuses it succeeded", proxy.Addr)
	}
	got := proxy.Requests()
	if len(got) == 0 {
		t.Errorf("ENVOY_NATS_SOCKS5_PROXY=%s: the proxy received no request", proxy.Addr)
	}
	for _, request := range got {
		if request != (testsocks5.Request{AddressType: 0x01, Address: "127.0.0.1:1"}) {
			t.Errorf("ENVOY_NATS_SOCKS5_PROXY=%s: the proxy received %+v, want every request for 127.0.0.1:1 as an IPv4 address (type 1)", proxy.Addr, got)
			break
		}
	}
}

// TestAProcessCreatesAStagedElementOnlyWhenTold checks that Dispatch refuses a plan that puts
// plan_role and a document that puts a check block carrying ci_repo, each of which its manifest
// stages for the next version, into a document that holds none, unless
// DISPATCH_TEST_CREATE_STAGED=1: without it, each is refused as an element the build reads but
// cannot write yet. It is the half of TestEverySettingReachesItsReader's case for that setting that
// starts Dispatch processes, apart so that it runs beside the other tests: it reads no process
// environment and no log.
//
// A subprocess runs the shipped manifest alone, so this test writes the elements the shipped
// manifest stages now that stand in a document by themselves: plan_role and check's ci_repo, the
// two elements it stages. The check keeps the rules of a check CI proves (ci_check set, no run, no
// when but the default before_merge, and a negative control), so the setting alone decides the
// answer. It moves to the next staged element at the version that makes them creatable. The hook
// on a made-up element is pmdoc's TestATestProcessCreatesAStagedElementOnlyWhenTold. This manifest
// creates the decision block and plan_task's merges, so each process, with the setting or without
// it, takes a document that puts a decision, and a plan that puts merges, into a document that
// holds none.
func TestAProcessCreatesAStagedElementOnlyWhenTold(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	staged := []struct{ element, name, content string }{
		{`typed block "plan_role"`, "plan.md", ":::plan_task{#default}\nShip it.\n:::\n\n:::plan_role{#prober type=\"testing\" model=\"m\"}\nProbe it.\n:::\n"},
		{`attribute "ci_repo" of typed block "check"`, "gate.md", "The gate CI proves.\n\n:::check{#gate ci_check=\"go-checks\" ci_repo=\"acme/widgets\" negative_control=\"Break the build and watch this fail.\"}\nThe build passes.\n:::\n"},
	}
	created := []struct{ element, name, content string }{
		{"a decision block", "decision.md", "The day it ships.\n\n:::decision{#decide}\nWe chose Friday.\n:::\n"},
		{"merges", "merges.md", ":::plan_task{#default merges=\"true\"}\nShip it.\n:::\n"},
	}
	for _, run := range []struct {
		env     map[string]string
		status  int
		refuses bool
	}{
		{env: nil, status: http.StatusBadRequest, refuses: true},
		{env: map[string]string{"DISPATCH_TEST_CREATE_STAGED": "1"}, status: http.StatusCreated},
	} {
		database := storetest.Open(t)
		process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: run.env})
		process.waitHealthy(t)
		process.createProject(t, "ACME", "Acme")
		key, _ := process.createIssueIn(t, "ACME", "Staged elements in documents of their own", "Ship it.")
		for _, document := range staged {
			body, err := json.Marshal(map[string]string{"name": document.name, "content": document.content})
			if err != nil {
				t.Fatal(err)
			}
			answer := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(body), asUser(dispatchTestLogin))
			var refused struct {
				Error string `json:"error"`
			}
			refusal := ""
			if run.refuses {
				refusal = "this Dispatch build reads " + document.element + " but cannot write it yet"
			}
			if err := json.Unmarshal(answer.body, &refused); err != nil || answer.status != run.status || !strings.Contains(refused.Error, refusal) {
				t.Errorf("%v: the post of a document holding %s answered %s, want %d %q", run.env, document.element, answer, run.status, refusal)
			}
		}
		for _, document := range created {
			body, err := json.Marshal(map[string]string{"name": document.name, "content": document.content})
			if err != nil {
				t.Fatal(err)
			}
			if answer := process.send(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(body), asUser(dispatchTestLogin)); answer.status != http.StatusCreated {
				t.Errorf("%v: the post of a document that puts %s into a document that holds none answered %s, want %d: this build creates it", run.env, document.element, answer, http.StatusCreated)
			}
		}
	}
}

// TestTheOwnerFallbackGrantsAnOwnerAtBoot checks that a process refuses to serve a project with
// no owner, and that DISPATCH_PROJECT_OWNER_FALLBACK gives it an owner and records the grant.
// It is the half of TestEverySettingReachesItsReader's case for that setting that starts
// Dispatch processes, apart so that it runs beside the other tests: it reads no process
// environment and no log.
func TestTheOwnerFallbackGrantsAnOwnerAtBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('operator@example.com', 'full');
		alter table projects disable trigger projects_owner_from_default;
		insert into projects (key, name, default_assignee) values ('STRAY', 'Its default never signed in', 'gone@example.com');
		alter table projects enable trigger projects_owner_from_default;
	`); err != nil {
		t.Fatalf("seed a project with no owner: %v", err)
	}
	refused := startDispatchProcess(t, database.Pool.Config().ConnString())
	refused.WaitExit(t, "its start over a project with no owner")
	output := refused.Output.String()
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("unset: Dispatch exited %d over a project with no owner, want 1:\n%s", code, output)
	}
	for _, named := range []string{"STRAY", "DISPATCH_PROJECT_OWNER_FALLBACK", "envoy-dispatch project-owner <KEY> <email>"} {
		if !strings.Contains(output, named) {
			t.Errorf("unset: Dispatch refused its start without naming %q:\n%s", named, output)
		}
	}
	served := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_PROJECT_OWNER_FALLBACK": "operator@example.com"},
	})
	served.waitHealthy(t)
	var owner string
	if err := database.Pool.QueryRow(ctx, `select owner from projects where key = 'STRAY'`).Scan(&owner); err != nil || owner != "operator@example.com" {
		t.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK=operator@example.com: STRAY's owner after the boot = %q, %v; want the operator", owner, err)
	}
	// The grant is recorded as an operator's grant is: one project.access_changed of
	// change owner on STRAY, by the fallback's system actor, and the server's record of
	// it, naming no previous owner and the operator as the owner it left.
	var appended, records int
	var actor, payload, recordOwner string
	if err := database.Pool.QueryRow(ctx, `
		select count(*), coalesce(max(e.actor->>'kind') || ':' || max(e.actor->>'id'), '<none>'),
			coalesce(max(e.payload::text), '<none>'), count(c.event_id),
			coalesce(max(c.principal), '<none>') || '|' || coalesce(max(c.owner), '<none>')
		from events e left join project_access_changes c on c.event_id = e.id
		where e.project_key = 'STRAY' and e.type = 'project.access_changed'
	`).Scan(&appended, &actor, &payload, &records, &recordOwner); err != nil {
		t.Fatalf("read STRAY's access events: %v", err)
	}
	if appended != 1 || records != 1 || actor != "system:DISPATCH_PROJECT_OWNER_FALLBACK" ||
		payload != `{"change": "owner", "project": "STRAY"}` || recordOwner != "|operator@example.com" {
		t.Errorf("STRAY's grant: %d event(s) by %s carrying %s, %d record(s) %s; want one event of change owner by "+
			"system:DISPATCH_PROJECT_OWNER_FALLBACK and one record naming no previous owner and the operator",
			appended, actor, payload, records, recordOwner)
	}
}

// TestBootRefusesAnEmptySigningKeyFileWithoutPanicking checks that when DISPATCH_SIGNING_KEY
// is unset and the signing-key file is empty, Dispatch exits 1 and names the file before the
// people store would panic. It is the half of TestEverySettingReachesItsReader's case for that
// setting that starts a Dispatch process, apart so that it runs beside the other tests:
// it reads no process environment and no log.
func TestBootRefusesAnEmptySigningKeyFileWithoutPanicking(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	home := t.TempDir()
	keyFile := filepath.Join(home, ".local", "share", "dispatch", "signing-key")
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{"HOME": home}})
	process.WaitExit(t, "its start with an empty signing-key file")
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the boot with an empty signing-key file exited %d, want 1:\n%s", code, output)
	}
	if !strings.Contains(output, `msg="dispatch: load signing key"`) || !strings.Contains(output, keyFile) || !strings.Contains(output, "is empty") {
		t.Errorf("the boot with an empty signing-key file did not refuse it by name (%s):\n%s", keyFile, output)
	}
	if strings.Contains(output, "panic") {
		t.Errorf("the boot with an empty signing-key file panicked:\n%s", output)
	}
}

// Every setting the document service takes from boot reaches the service main builds
// (newDocumentService, through documentDeps): boot's seven values, each one distinct, are each
// found on the dependencies the service is built from.
func TestDocumentDepsCarryEveryBootSetting(t *testing.T) {
	t.Parallel()
	boot := bootConfig{
		SettleDelay:       11 * time.Second,
		MarkWait:          12 * time.Second,
		UnrecordedMarkTTL: 13 * time.Second,
		EditNoticeQuiet:   14 * time.Second,
		MaxLiveRooms:      15,
		MaxDocConnections: 16,
		TestHooksEnabled:  true,
	}
	got := documentDeps(boot, "", docs.Deps{})
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"Settle", got.Settle, boot.SettleDelay},
		{"MarkWait", got.MarkWait, boot.MarkWait},
		{"UnrecordedMarkTTL", got.UnrecordedMarkTTL, boot.UnrecordedMarkTTL},
		{"EditNoticeQuiet", got.EditNoticeQuiet, boot.EditNoticeQuiet},
		{"MaxLiveRooms", got.MaxLiveRooms, boot.MaxLiveRooms},
		{"MaxDocConnections", got.MaxDocConnections, boot.MaxDocConnections},
		{"TestHooks", got.TestHooks, boot.TestHooksEnabled},
	} {
		if field.got != field.want {
			t.Errorf("docs.Deps.%s = %v, want boot's %v: documentDeps drops the setting", field.name, field.got, field.want)
		}
	}
}

// The document service reads dashboard links at the origins the API reads them at: from one boot,
// with a served and a former address, the origins documentDeps gives the service are the ones
// api.NewDeps builds (Deps.Origins) from what main hands the router (appContextOptions), whatever
// the server URL ends in, and both read `/issues/ABC-1` under a server URL ending in `//`, one `/`
// or none as an issue, and so at the served and the former address.
func TestDocumentDepsReadLinksAsTheAPIDoes(t *testing.T) {
	t.Parallel()
	boot := bootConfig{ServedOrigins: []string{"https://b.example.test"}, FormerOrigins: []string{"https://old.example.test"}}
	documents := docs.New(docs.Deps{})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	for _, serverURL := range []string{"https://dispatch.example", "https://dispatch.example/", "https://dispatch.example//"} {
		options := appContextOptions(boot, routes.AppContextOptions{ServerURL: serverURL})
		apiDeps, err := api.NewDeps(api.DepsInput{ServerURL: options.ServerURL, ServedOrigins: options.ServedOrigins, FormerOrigins: options.FormerOrigins, Docs: documents})
		if err != nil {
			t.Fatalf("api.NewDeps: %v", err)
		}
		docOrigins := documentDeps(boot, serverURL, docs.Deps{}).Origins
		if !reflect.DeepEqual(docOrigins, apiDeps.Origins) {
			t.Errorf("server URL %q: the document service reads links at %q and the API at %q, want one list", serverURL, docOrigins.Hosts(), apiDeps.Origins.Hosts())
		}
		for _, page := range []string{"https://dispatch.example/issues/ABC-1", "https://b.example.test/issues/ABC-1", "https://old.example.test/issues/ABC-1"} {
			apiRead, documentRead := text.Extract(page, apiDeps.Origins), text.Extract(page, docOrigins)
			if len(apiRead) != 1 || apiRead[0].Kind != "issue" || len(documentRead) != 1 || documentRead[0].Kind != "issue" {
				t.Errorf("server URL %q: the API reads %s as %+v and the document service as %+v, want the issue in both", serverURL, page, apiRead, documentRead)
			}
		}
	}
}

// documentCapReachesTheService hands name, one of the document service's caps, to the service
// main builds (newDocumentService) through the settings read alone, and reads back the cap it
// sets (capOf of docs.Service.RoomCapsForTest): unset, the service's own default of 1,000; set,
// its value; and a value that is not a positive integer refuses startup naming it.
func documentCapReachesTheService(t *testing.T, name string, capOf func(rooms, connections int) int) {
	t.Helper()
	for value, want := range map[string]int{"": 1000, " 25 ": 25} {
		boot := resolveWith(t, map[string]string{name: value})
		documents, _ := newDocumentService(boot, "", docs.Deps{})
		t.Cleanup(func() {
			if err := documents.Shutdown(context.Background()); err != nil {
				t.Errorf("shut the document service down: %v", err)
			}
		})
		if got := capOf(documents.RoomCapsForTest()); got != want {
			t.Errorf("%s=%q: the document service's cap is %d, want %d", name, value, got, want)
		}
	}
	for _, invalid := range []string{"0", "-5", "+3", "1.5", "lots"} {
		refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
	}
}

// whoamiAs is GET /api/v1/whoami from handler with token as the bearer, from behind a load
// balancer that saw the caller at the end of forwardedFor when it is not empty.
func whoamiAs(handler http.Handler, token, forwardedFor string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	if forwardedFor != "" {
		request.Header.Set("X-Forwarded-For", forwardedFor)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// answersSharedToken reports whether a whoami response names the shared token: an agent with no
// owner.
func answersSharedToken(response *httptest.ResponseRecorder) bool {
	var caller struct {
		Kind  string  `json:"kind"`
		Owner *string `json:"owner"`
	}
	return response.Code == http.StatusOK && json.Unmarshal(response.Body.Bytes(), &caller) == nil &&
		caller.Kind == "agent" && caller.Owner == nil
}

// With DISPATCH_AGENT_TOKEN holding several values, the server main builds from the setting
// accepts every one on the HTTP API and refuses a value the setting does not list. A request that
// authenticates with a value after the first is logged once per address and User-Agent, with the
// load balancer's address and never a token.
func sharedAgentTokenListReachesTheAPI(t *testing.T) {
	// The server's request goroutines write the log while the test reads it.
	var logged cmdtest.LockedBuffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logged, nil))
	previousTokenLines := func() []map[string]any {
		t.Helper()
		var lines []map[string]any
		for _, line := range strings.Split(logged.String(), "\n") {
			var decoded map[string]any
			if json.Unmarshal([]byte(line), &decoded) == nil && decoded["msg"] == "dispatch: request authenticated with a previous shared agent token" {
				lines = append(lines, decoded)
			}
		}
		return lines
	}

	boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_TOKEN": "new-token\nold-token"})
	handler := routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t)})

	for _, token := range []string{"new-token", "old-token"} {
		if response := whoamiAs(handler, token, "198.51.100.9, 203.0.113.7"); !answersSharedToken(response) {
			t.Errorf("GET /api/v1/whoami with %s answered %d %s, want 200 naming the shared token", token, response.Code, response.Body.String())
		}
	}
	if response := whoamiAs(handler, "third-token", "203.0.113.7"); response.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/whoami with a value the setting does not list answered %d %s, want 401", response.Code, response.Body.String())
	}

	// Again within the window from the same caller: nothing more is logged.
	whoamiAs(handler, "old-token", "203.0.113.7")
	lines := previousTokenLines()
	if len(lines) != 1 {
		t.Fatalf("previous-token log lines = %v, want one for the API caller", lines)
	}
	for key, value := range map[string]any{"entry": float64(2), "address": "203.0.113.7", "path": "/api/v1/whoami"} {
		if lines[0][key] != value {
			t.Errorf("the previous-token log line's %s = %v, want %v (line %v)", key, lines[0][key], value, lines[0])
		}
	}
	for _, token := range []string{"new-token", "old-token", "third-token"} {
		if strings.Contains(logged.String(), token) {
			t.Errorf("the log holds the token %q", token)
		}
	}
}

// TestACredentialPageWithAnUnreadableAccountTokenDoesNotBlameTheBroker: Dispatch's boot no longer
// reads the file DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names, so a wrong path or an empty file
// boots, and only the first credential page finds it out. That call never reaches the broker, so
// the answer must not be AGENT_SECRETS_UNAVAILABLE, the code that tells an operator the broker is
// unreachable: what is wrong is Dispatch's own credential, which the operator fixes in Dispatch's
// deployment, not in the broker's.
func TestACredentialPageWithAnUnreadableAccountTokenDoesNotBlameTheBroker(t *testing.T) {
	t.Parallel()
	for name, tokenFile := range map[string]string{
		"a path that does not exist": filepath.Join(t.TempDir(), "missing"),
		"an empty file":              writeFile(t, "account-token", "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				_, _ = w.Write([]byte(`{"requests":[]}`))
			}))
			defer broker.Close()
			boot := resolveWith(t, map[string]string{
				"DISPATCH_AGENT_SECRETS_URL":                broker.URL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": tokenFile,
			})
			request := signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/credential-requests?approver=me", nil), "alice")
			response := httptest.NewRecorder()
			routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, request)
			if called {
				t.Fatal("the broker was called with no token Dispatch could read")
			}
			var answer struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("GET /api/v1/credential-requests answered %d %s, which is not a JSON error", response.Code, response.Body.String())
			}
			if answer.Code == "AGENT_SECRETS_UNAVAILABLE" {
				t.Fatalf("GET /api/v1/credential-requests = %d %s: the broker was never called, so the answer must name Dispatch's own unreadable ServiceAccount token, not an unreachable broker", response.Code, response.Body.String())
			}
		})
	}
}
