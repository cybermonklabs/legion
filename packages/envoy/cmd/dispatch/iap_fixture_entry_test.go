package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// iapFixtureServeEnv marks a copy of this test binary that the Dispatch e2e harness starts as a
// process of its isolated signed-IAP pair (packages/dispatch/e2e/iap-pair.ts, through
// e2e/run-server.sh under DISPATCH_E2E_IDENTITY=iap): TestMain runs serveIAPFixture in it and
// runs no test. The harness names the binary in DISPATCH_E2E_IAP_SERVER_BIN: this package's
// dispatch_test_inner as //packages/envoy:dispatch_e2e_verified_github_binaries builds it, or
// `go test -c ./cmd/dispatch` in a run outside Bazel.
const iapFixtureServeEnv = "DISPATCH_E2E_IAP_FIXTURE_SERVE"

// iapFixtureKeySetEnv names the IAP key set the fixture role trusts: the JWK set the harness's
// IAP fixture proxy serves on loopback (packages/dispatch/e2e/iap-fixture-proxy.ts).
const iapFixtureKeySetEnv = "DISPATCH_E2E_IAP_KEY_SET_URL"

// serveIAPFixture is the test-only signed-IAP process entry: the real Dispatch application
// (runDispatch, which main runs), resolved from the process's settings as main resolves them
// (prepareStartup), with one change, bootConfig.IAPKeySetURL, which no setting can make and which
// iapBoot sets in the package's in-process IAP tests: IAP's keys are read from the harness's
// loopback key set instead of Google's. Everything else IAP verification checks stays
// production's: IAP's issuer, the DISPATCH_IAP_AUDIENCE audience, ES256 alone and the expiry
// with IAP's skew (oidc.NewIAPVerifier). It refuses a key set that is not a loopback http URL, and
// a process whose settings name no IAP identity, before anything connects. Only this test binary
// holds it: a production build has no entry that names a key set.
func serveIAPFixture() {
	keySet, err := iapFixtureKeySet(os.Getenv(iapFixtureKeySetEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch IAP fixture: %v\n", err)
		os.Exit(2)
	}
	startup := prepareStartup()
	if startup.boot.IAPAudience == "" {
		fmt.Fprintln(os.Stderr, "dispatch IAP fixture: the settings name no IAP identity; set DISPATCH_IDENTITY=iap with DISPATCH_IAP_AUDIENCE")
		os.Exit(2)
	}
	startup.boot.IAPKeySetURL = keySet
	runDispatch(startup)
}

// iapFixtureKeySet is value, the key set the fixture role is told to trust, when it is an http
// URL on 127.0.0.1 with a port and a path, and a refusal naming iapFixtureKeySetEnv for any
// other: an empty value, Google's own set (production's, which no fixture signs for), another
// host, a name that resolves elsewhere, and an address with no port.
func iapFixtureKeySet(value string) (string, error) {
	parsed, err := url.Parse(value)
	if value == "" || err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" ||
		parsed.Port() == "" || parsed.Path == "" || parsed.User != nil {
		return "", fmt.Errorf("%s must be the harness's loopback key set, http://127.0.0.1:<port>/<path>, not %q", iapFixtureKeySetEnv, value)
	}
	return value, nil
}

// The fixture role trusts a loopback key set and nothing else, so no value of its one input can
// point it at a key set on another machine, or at Google's own.
func TestTheIAPFixtureTakesALoopbackKeySetAlone(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"http://127.0.0.1:43641/_iap/keys",
		"http://127.0.0.1:1/keys",
	} {
		if got, err := iapFixtureKeySet(value); err != nil || got != value {
			t.Errorf("iapFixtureKeySet(%q) = %q, %v; want it taken as it is", value, got, err)
		}
	}
	for _, value := range []string{
		"",
		oidc.IAPKeySetURL,
		"https://127.0.0.1:43641/_iap/keys",
		"http://localhost:43641/_iap/keys",
		"http://10.0.0.5:43641/_iap/keys",
		"http://127.0.0.1/_iap/keys",
		"http://127.0.0.1:43641",
		"http://user@127.0.0.1:43641/_iap/keys",
	} {
		if _, err := iapFixtureKeySet(value); err == nil || !strings.Contains(err.Error(), iapFixtureKeySetEnv) {
			t.Errorf("iapFixtureKeySet(%q): %v, want a refusal naming %s", value, err, iapFixtureKeySetEnv)
		}
	}
}

// A copy started with iapFixtureServeEnv=1 and a loopback key set runs the real entry: given -h,
// prepareStartup reads it as a subcommand it does not know and refuses it, exit 2, exactly as
// main does. In a build without TestMain, the testing package reads -h before any test runs,
// prints its own flag usage and exits 0, so this test fails there by name and its copy starts no
// copy of its own. A copy with no key set refuses before it reads a setting. As in
// TestACopyStartedAsTheServerRunsMain, the real entry first logs one line for the Go memory limit
// (setGoMemoryLimit), and the refusal is the line after it.
func TestACopyStartedAsTheIAPFixtureRunsTheRealEntry(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(dispatchCopy(t), "-h")
	cmd.Env = append(os.Environ(), iapFixtureServeEnv+"=1", iapFixtureKeySetEnv+"=http://127.0.0.1:9/keys")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	limitLine, refusal, _ := strings.Cut(string(out), "\n")
	if want := `envoy-dispatch: unknown subcommand "-h"`; !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(limitLine, "go memory limit") || !strings.HasPrefix(refusal, want) {
		t.Fatalf("a copy started as the IAP fixture with -h: %v, want exit 2, the Go memory limit's line and then a refusal that starts %q\n%s", err, want, out)
	}
	keyless := exec.Command(dispatchCopy(t))
	keyless.Env = append(os.Environ(), iapFixtureServeEnv+"=1", iapFixtureKeySetEnv+"=")
	out, err = keyless.CombinedOutput()
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), iapFixtureKeySetEnv) {
		t.Fatalf("a copy started as the IAP fixture with no key set: %v, want exit 2 naming %s\n%s", err, iapFixtureKeySetEnv, out)
	}
}

// iapAssertionAs is an assertion key signs, in IAP's shape, for the Google account subject of
// email in the Workspace domain example.com, to audience, issued by issuer, expiring at exp.
func iapAssertionAs(t *testing.T, keys *oidctest.Issuer, key *oidctest.Key, issuer, audience, subject, email string, exp time.Time) string {
	t.Helper()
	return keys.Mint(t, key, map[string]any{
		"iss": issuer, "aud": audience, "sub": subject, "email": email, "hd": "example.com",
		"iat": exp.Add(-10 * time.Minute).Unix(), "exp": exp.Unix(),
	})
}

// The IAP fixture changes the key set alone, so the router it serves keeps every check IAP
// verification makes: an assertion IAP's key signed for the audience is a verified browser person
// whose GitHub account status reads and whose same-origin link start (POST /auth/github/start)
// goes to GitHub's authorization, while a cross-site start of the same person starts nothing. A
// wrong issuer, a wrong audience, another key claiming IAP's key id, an expired assertion, an
// assertion with no subject and the unsigned headers IAP also writes each give no GitHub
// principal, at both versions' status read and at the link start: a refusal, never a server error.
func TestTheIAPFixtureRouterKeepsEveryIAPCheckAndNamesAVerifiedPrincipal(t *testing.T) {
	t.Parallel()
	keys, signing := iapKeySet(t)
	forger := oidctest.NewES256Key(t, "iap-key")
	boot := iapBoot(t, keys, githubLinkSettings(nil))
	handler := routerFor(t, boot, routes.AppContextOptions{People: peopleStore(t)})
	now := time.Now()
	const subject, email = "accounts.google.com:118000000000000000001", "A.Person@example.com"
	const origin = "http://dispatch.test"
	ask := func(method, path, from, assertion string, headers map[string]string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, origin+path, nil)
		if from != "" {
			request.Header.Set("Origin", from)
		}
		if assertion != "" {
			request.Header.Set("X-Goog-IAP-JWT-Assertion", assertion)
		}
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	startsGitHub := func(response *httptest.ResponseRecorder) bool {
		return (response.Code == http.StatusFound || response.Code == http.StatusSeeOther) &&
			strings.Contains(response.Header().Get("Location"), "/login/oauth/authorize")
	}
	valid := iapAssertionAs(t, keys, signing, oidc.IAPIssuer, testIAPAudience, subject, email, now.Add(9*time.Minute))
	for _, path := range []string{"/api/v1/me/github-account", "/api/v2/me/github-account"} {
		if response := ask(http.MethodGet, path, "", valid, nil); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"unlinked"`) {
			t.Fatalf("GET %s with a valid assertion: %d %s, want 200 naming an unlinked account", path, response.Code, response.Body.String())
		}
	}
	if start := ask(http.MethodPost, "/auth/github/start", origin, valid, nil); !startsGitHub(start) {
		t.Errorf("a same-origin POST /auth/github/start with a valid assertion: %d (Location %q), want a redirect to GitHub's authorization", start.Code, start.Header().Get("Location"))
	}
	if start := ask(http.MethodPost, "/auth/github/start", "https://elsewhere.example", valid, nil); start.Code != http.StatusForbidden || startsGitHub(start) {
		t.Errorf("a cross-site POST /auth/github/start with a valid assertion: %d (Location %q), want 403 and no link started", start.Code, start.Header().Get("Location"))
	}
	if start := ask(http.MethodGet, "/auth/github/start", "", valid, nil); startsGitHub(start) || start.Code >= http.StatusInternalServerError {
		t.Errorf("GET /auth/github/start with a valid assertion: %d (Location %q), want no link started: a start is a same-origin POST", start.Code, start.Header().Get("Location"))
	}
	refused := map[string]struct {
		assertion string
		headers   map[string]string
	}{
		"wrong issuer":   {iapAssertionAs(t, keys, signing, "https://accounts.google.com", testIAPAudience, subject, email, now.Add(9*time.Minute)), nil},
		"wrong audience": {iapAssertionAs(t, keys, signing, oidc.IAPIssuer, "/projects/123456789012/global/backendServices/1", subject, email, now.Add(9*time.Minute)), nil},
		"forged key":     {iapAssertionAs(t, keys, forger, oidc.IAPIssuer, testIAPAudience, subject, email, now.Add(9*time.Minute)), nil},
		"expired":        {iapAssertionAs(t, keys, signing, oidc.IAPIssuer, testIAPAudience, subject, email, now.Add(-2*time.Minute)), nil},
		"no subject":     {iapAssertionAs(t, keys, signing, oidc.IAPIssuer, testIAPAudience, "", email, now.Add(9*time.Minute)), nil},
		"unsigned headers": {"", map[string]string{
			"X-Goog-Authenticated-User-Email": "accounts.google.com:" + email,
			"X-Goog-Authenticated-User-Id":    subject,
		}},
	}
	for name, tc := range refused {
		for _, path := range []string{"/api/v1/me/github-account", "/api/v2/me/github-account"} {
			if response := ask(http.MethodGet, path, "", tc.assertion, tc.headers); response.Code < 400 || response.Code >= 500 {
				t.Errorf("%s at GET %s: %d %s, want a refusal that names no person", name, path, response.Code, response.Body.String())
			}
		}
		start := ask(http.MethodPost, "/auth/github/start", origin, tc.assertion, tc.headers)
		if startsGitHub(start) || start.Code >= 500 || start.Code < 300 {
			t.Errorf("%s at a same-origin POST /auth/github/start: %d %s (Location %q), want a refusal or a sign-in redirect that starts no link", name, start.Code, start.Body.String(), start.Header().Get("Location"))
		}
	}
}
