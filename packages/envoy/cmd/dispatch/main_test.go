package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/testnatsstream"
)

// signInEnvironment is a cookie-identity boot environment with all four sign-in settings.
func signInEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DATABASE_URL":                  "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":          "agent-token",
		"DISPATCH_SIGNIN_ISSUER":        "https://issuer.example/pool",
		"DISPATCH_SIGNIN_CLIENT_ID":     "dispatch-client",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret",
		"DISPATCH_SIGNIN_GROUP":         "dispatch-members",
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

func headerIdentityEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

// testIAPAudience is the audience IAP signs for the test's load balancer backend service.
const testIAPAudience = "/projects/123456789012/global/backendServices/9876543210"

// iapIdentityEnvironment is an IAP-identity boot environment admitting the people of example.com:
// the identity, its audience and the domain, and no other sign-in setting.
func iapIdentityEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DATABASE_URL":           "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":   "agent-token",
		"DISPATCH_IDENTITY":      "iap",
		"DISPATCH_IAP_AUDIENCE":  testIAPAudience,
		"DISPATCH_SIGNIN_DOMAIN": "example.com",
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

// iapKeySet is a key set served on this machine in IAP's place, so no test calls Google, with the
// ES256 key it publishes; iapBoot is boot pointed at it, as no setting can point a server.
func iapKeySet(t *testing.T) (*oidctest.Issuer, *oidctest.Key) {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "iap-key")
	keys.Publish(signing)
	return keys, signing
}

func iapBoot(t *testing.T, keys *oidctest.Issuer, overrides map[string]string) bootConfig {
	t.Helper()
	boot, err := resolveBootConfig(envGetter(iapIdentityEnvironment(overrides)))
	if err != nil {
		t.Fatalf("resolve an IAP boot: %v", err)
	}
	boot.IAPKeySetURL = keys.URL() + "/keys"
	return boot
}

// iapAssertion is the assertion IAP signs with key for a Google account of hd, A.Person@<hd>,
// to audience.
func iapAssertion(t *testing.T, keys *oidctest.Issuer, key *oidctest.Key, audience, hd string) string {
	t.Helper()
	now := time.Now()
	return keys.Mint(t, key, map[string]any{
		"iss": oidc.IAPIssuer, "aud": audience, "sub": "accounts.google.com:118000000000000000001",
		"email": "A.Person@" + hd, "hd": hd, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(),
	})
}

// iapWhoami answers GET /auth/whoami from handler carrying assertion, when it is not empty, and
// headers.
func iapWhoami(handler http.Handler, assertion string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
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

func TestResolveBootConfigReadsIAPIdentity(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(iapIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY": " iap "})))
	if err != nil {
		t.Fatalf("resolve boot config: %v", err)
	}
	if boot.IAPAudience != testIAPAudience || boot.IAPKeySetURL != oidc.IAPKeySetURL || boot.SignInDomain != "example.com" ||
		boot.IdentityHeader != "" || boot.SignInIssuer != "" {
		t.Fatalf("boot = %#v, want IAP identity for %s over IAP's own key set, admitting example.com", boot, testIAPAudience)
	}
}

// IAP signs people in, so an IAP server takes the domain it admits and no other sign-in setting,
// an audience of the shape IAP signs for, and no dev sign-in; the audience is refused under any
// other identity, which would leave it unread.
func TestResolveBootConfigFencesIAPIdentity(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"DISPATCH_SIGNIN_ISSUER":        "https://accounts.google.com",
		"DISPATCH_SIGNIN_CLIENT_ID":     "dispatch-client",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret",
		"DISPATCH_SIGNIN_GROUP":         "dispatch-members",
	} {
		if _, err := resolveBootConfig(envGetter(iapIdentityEnvironment(map[string]string{name: value}))); err == nil ||
			!strings.Contains(err.Error(), name+" must be unset under DISPATCH_IDENTITY=iap") {
			t.Errorf("IAP identity with %s: err = %v, want a refusal naming it", name, err)
		}
	}
	for _, tc := range []struct {
		overrides map[string]string
		naming    string
	}{
		{map[string]string{"DISPATCH_SIGNIN_DOMAIN": ""}, "DISPATCH_IDENTITY=iap needs DISPATCH_SIGNIN_DOMAIN"},
		{map[string]string{"DISPATCH_SIGNIN_DOMAIN": "Example.com"}, "DISPATCH_SIGNIN_DOMAIN must be a lowercase domain name"},
		{map[string]string{"DISPATCH_IAP_AUDIENCE": ""}, "DISPATCH_IAP_AUDIENCE required"},
		{map[string]string{"DISPATCH_IAP_AUDIENCE": "123456789012-client.apps.googleusercontent.com"}, "DISPATCH_IAP_AUDIENCE=\"123456789012-client.apps.googleusercontent.com\" must be the audience IAP signs"},
		{map[string]string{"DISPATCH_IAP_AUDIENCE": "/projects/example-project/global/backendServices/1"}, "begins /projects/<project number>/"},
	} {
		if _, err := resolveBootConfig(envGetter(iapIdentityEnvironment(tc.overrides))); err == nil || !strings.Contains(err.Error(), tc.naming) {
			t.Errorf("IAP identity with %v: err = %v, want a refusal naming %q", tc.overrides, err, tc.naming)
		}
	}
	for name, environment := range map[string]map[string]string{
		"cookie identity": signInEnvironment(map[string]string{"DISPATCH_IAP_AUDIENCE": testIAPAudience}),
		"header identity": headerIdentityEnvironment(map[string]string{"DISPATCH_IAP_AUDIENCE": testIAPAudience}),
	} {
		if _, err := resolveBootConfig(envGetter(environment)); err == nil || !strings.Contains(err.Error(), "DISPATCH_IAP_AUDIENCE is read only with DISPATCH_IDENTITY=iap") {
			t.Errorf("%s with DISPATCH_IAP_AUDIENCE: err = %v, want a refusal naming it", name, err)
		}
	}
	_, err := resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_IDENTITY": "iap", "DISPATCH_IAP_AUDIENCE": testIAPAudience, "DISPATCH_SIGNIN_DOMAIN": "example.com",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_IDENTITY must be cookie") {
		t.Errorf("dev sign-in with IAP identity: err = %v, want a refusal naming DISPATCH_IDENTITY", err)
	}
}

// noSignInEnvironment is a cookie-identity boot environment with no sign-in setting: the sandbox
// deployment, which has no sign-in client and asks nobody to sign in. What is left is what every
// boot takes, the database and the agent token.
func noSignInEnvironment(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DATABASE_URL":         "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN": "agent-token",
	}
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

func TestResolveBootConfigReadsTheFourSignInSettings(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(signInEnvironment(nil)))
	if err != nil {
		t.Fatalf("resolve boot config: %v", err)
	}
	if boot.IdentityHeader != "" || boot.SignInIssuer != "https://issuer.example/pool" || boot.SignInClientID != "dispatch-client" ||
		boot.SignInClientSecret != "client-secret" || boot.SignInGroup != "dispatch-members" {
		t.Fatalf("boot = %#v, want cookie identity with the four sign-in settings", boot)
	}
}

// googleSignInEnvironment is a cookie-identity boot environment that signs people in with Google
// for the Workspace domain example.com: Google's issuer, the client, and the domain in place of a
// group.
func googleSignInEnvironment(overrides map[string]string) map[string]string {
	values := signInEnvironment(map[string]string{
		"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com",
		"DISPATCH_SIGNIN_GROUP":  "",
		"DISPATCH_SIGNIN_DOMAIN": "example.com",
	})
	for name, value := range overrides {
		values[name] = value
	}
	return values
}

func TestResolveBootConfigReadsTheDomainSignIn(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": " example.com "})))
	if err != nil {
		t.Fatalf("resolve boot config: %v", err)
	}
	if boot.SignInIssuer != "https://accounts.google.com" || boot.SignInClientID != "dispatch-client" ||
		boot.SignInClientSecret != "client-secret" || boot.SignInDomain != "example.com" || boot.SignInGroup != "" {
		t.Fatalf("boot = %#v, want Google's issuer, the client and the domain example.com with no group", boot)
	}
}

// Sign-in set in part refuses the boot and names the whole shortfall in one run: the settings it
// was given, and the ones it still misses. The case below is the issuer, the client and the
// secret with neither a group nor a domain, which admits nobody.
func TestResolveBootConfigRefusesAPartialSignIn(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{"DISPATCH_SIGNIN_GROUP": ""})))
	if want := "Google sign-in needs DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET and one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN: DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET set, DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN missing"; err == nil || err.Error() != want {
		t.Fatalf("sign-in with neither a group nor a domain: err = %v, want %q", err, want)
	}
}

// Each sign-in setting the server cannot use refuses the boot with its own text, and an input that
// trips two checks gets the first: both set, a partial set, a domain under another issuer, a
// malformed domain, a group under Google's issuer.
func TestResolveBootConfigRefusesSignInSettingsItCannotUse(t *testing.T) {
	t.Parallel()
	const lead = "Google sign-in needs DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET and one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN: "
	const both = "DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set; set one: a Cognito pool's group, or a Google Workspace domain"
	noSignIn := map[string]string{"DATABASE_URL": "postgres://dispatch", "DISPATCH_AGENT_TOKEN": "agent-token"}
	issuerUserinfo := "madeUpIssuerUser0123:madeUpIssuerSecret0123" + "@"
	const queryToken = "madeUpQueryToken0123456789"
	// The two issuers the domain refusal prints through redact.URL, each written once and handed to
	// both the environment and the rule. The path token's first letter is written %6D, an encoded
	// "m", so the check below looks for the rest of it, the part no encoding changes.
	const schemelessIssuer = "accounts.google.com"
	const pathTokenTail = "adeUpPathToken0123456789"
	const encodedPathIssuer = "https://issuer.example/%6D" + pathTokenTail
	with := func(base, overrides map[string]string) map[string]string {
		values := map[string]string{}
		for name, value := range base {
			values[name] = value
		}
		for name, value := range overrides {
			values[name] = value
		}
		return values
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"both a group and a domain", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}), both},
		{"both, with the secret missing too", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com", "DISPATCH_SIGNIN_CLIENT_SECRET": ""}), both},
		{"a domain alone", with(noSignIn, map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}),
			lead + "DISPATCH_SIGNIN_DOMAIN set, DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET missing"},
		{"a domain without its secret", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_CLIENT_SECRET": ""}),
			lead + "DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_DOMAIN set, DISPATCH_SIGNIN_CLIENT_SECRET missing"},
		{"an issuer and a client with no secret, group or domain", with(noSignIn, map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com", "DISPATCH_SIGNIN_CLIENT_ID": "dispatch-client"}),
			lead + "DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID set, DISPATCH_SIGNIN_CLIENT_SECRET, DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN missing"},
		{"a domain under a Cognito pool", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/pool"}),
			"DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER https://accounts.google.com, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is https://issuer.example/pool"},
		// The issuer is printed through redact.URL, whose text is read from the rule, never written
		// out here: a value with no scheme is no plain http(s) URL.
		{"a domain under Google's schemeless issuer", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": schemelessIssuer}),
			"DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER https://accounts.google.com, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is " + redact.URL(schemelessIssuer)},
		// A made-up token percent-encoded in the issuer's path, which loads: the domain refusal
		// prints no part of it.
		{"a domain under an issuer with an encoded token in its path", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": encodedPathIssuer}),
			"DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER https://accounts.google.com, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is " + redact.URL(encodedPathIssuer)},
		{"a malformed domain under another issuer", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/pool", "DISPATCH_SIGNIN_DOMAIN": "Example.com"}),
			"DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER https://accounts.google.com, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is https://issuer.example/pool"},
		{"a group under Google's issuer", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com"}),
			"DISPATCH_SIGNIN_GROUP is a Cognito pool's group, and a token from https://accounts.google.com carries none; set DISPATCH_SIGNIN_DOMAIN instead"},
		// A made-up user name and password in either issuer: refused naming the setting alone.
		{"a sign-in issuer holding a credential", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://" + issuerUserinfo + "issuer.example/pool"}),
			"DISPATCH_SIGNIN_ISSUER cannot be read: it holds a user name or a password, which no issuer URL has"},
		{"a service-token issuer holding a credential", with(noSignIn, map[string]string{"DISPATCH_OIDC_ISSUER": "https://" + issuerUserinfo + "oidc.example/id/CLUSTER", "DISPATCH_OIDC_AUDIENCE": "dispatch"}),
			"DISPATCH_OIDC_ISSUER cannot be read: it holds a user name or a password, which no issuer URL has"},
		// A made-up token in an issuer's query or fragment, which no issuer identifier has: refused
		// naming the setting alone, before the domain refusal would print the issuer.
		{"a sign-in issuer with a token in its query", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/?token=" + queryToken}),
			"DISPATCH_SIGNIN_ISSUER cannot be read: it holds a query or a fragment, which no issuer identifier has"},
		{"a sign-in issuer with a token in its fragment", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/#" + queryToken}),
			"DISPATCH_SIGNIN_ISSUER cannot be read: it holds a query or a fragment, which no issuer identifier has"},
		{"a service-token issuer with a token in its query", with(noSignIn, map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example/id/CLUSTER?token=" + queryToken, "DISPATCH_OIDC_AUDIENCE": "dispatch"}),
			"DISPATCH_OIDC_ISSUER cannot be read: it holds a query or a fragment, which no issuer identifier has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := resolveBootConfig(envGetter(tc.env)); err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			} else if strings.Contains(err.Error(), pathTokenTail) {
				t.Errorf("err = %v, which holds part of the token in the issuer's path", err)
			}
		})
	}
	for _, domain := range []string{"Example.com", "example", "exa_mple.com", "https://example.com", "alice@example.com", "-example.com", "example-.com", "example..com", ".example.com", "example.com.", "ex ample.com", strings.Repeat("a", 64) + ".com", strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com"} {
		_, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain})))
		if want := "DISPATCH_SIGNIN_DOMAIN must be a lowercase domain name such as example.com; got a value of " + strconv.Itoa(len(domain)) + " characters"; err == nil || err.Error() != want {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: err = %v, want %q", domain, err, want)
		}
	}
	for _, domain := range []string{"example.com", "d.example", "eng.example.co.uk", "x-1.example", strings.Repeat("a", 63) + ".com"} {
		if _, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain}))); err != nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: %v, want accepted", domain, err)
		}
	}
}

// A setting a release removed is refused, never silently ignored.
func TestResolveBootConfigRefusesRemovedSettings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"DISPATCH_ALLOWED_LOGINS", "DISPATCH_APP_CLIENT_SECRET", "COHERE_API_KEY", "DISPATCH_AGENT_SECRETS_TOKEN", "DISPATCH_AGENT_SECRETS_TOKEN_FILE", "DISPATCH_ASSET_STORE_BUCKET", "DISPATCH_REPO_PROJECTS", "DISPATCH_DEFAULT_PROJECT"} {
		_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{name: "value"})))
		if err == nil || !strings.Contains(err.Error(), name+" is no longer read") {
			t.Errorf("%s set: err = %v, want a refusal naming it", name, err)
		}
	}
	// Each refusal says what replaced the setting.
	for name, wants := range map[string][]string{
		// Meaning search reaches Cohere through either place, and the refusal names both.
		"COHERE_API_KEY": {"AWS Bedrock", "Azure AI Foundry", "DISPATCH_EMBEDDER"},
		// A project's default repository replaced the mapping the boot seeded.
		"DISPATCH_REPO_PROJECTS": {"PUT /api/v1/projects/{key}/default-repository", "Settings → Projects"},
		// An import names its own project: no project is found from a repository.
		"DISPATCH_DEFAULT_PROJECT": {"an import names its project in the create's `project`"},
	} {
		_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{name: "value"})))
		for _, want := range wants {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s set: err = %v, want it to name %q", name, err, want)
			}
		}
	}
	// The status-scope switch is refused at either value it took, so neither on nor off boots.
	for _, value := range []string{"on", "off"} {
		_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{"DISPATCH_LEGION_STATUS_SCOPE": value})))
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_LEGION_STATUS_SCOPE is no longer read and must be unset") {
			t.Errorf("DISPATCH_LEGION_STATUS_SCOPE=%s: err = %v, want a refusal naming it as removed", value, err)
		}
	}
}

// A deployment that sets DISPATCH_VERDICT_APP_ID or DISPATCH_REVIEWER_APP_ID starts: the
// server reads neither for anything, so a value that is no App id starts as well as one that is,
// and the start logs one line for each that is set, naming it and saying it is no longer read.
func TestABootThatSetsARetiredAppIDStartsAndLogsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_VERDICT_APP_ID":  "not an App id",
		"DISPATCH_REVIEWER_APP_ID": "5341243",
	}})
	process.waitHealthy(t)
	for _, name := range []string{"DISPATCH_VERDICT_APP_ID", "DISPATCH_REVIEWER_APP_ID"} {
		lines := process.logLines(name)
		if len(lines) != 1 || !strings.Contains(lines[0], "no longer read") {
			t.Errorf("the start logged %d lines naming %s (%q), want one saying it is no longer read:\n%s", len(lines), name, lines, process.Output.String())
		}
	}
}

// ciEvidenceBucket is the bucket a head's CI evidence moves to out of the CI state bucket
// (cievidence.BucketName), which Dispatch neither opens nor writes.
const ciEvidenceBucket = "envoy_ci_evidence"

// ciRead is the path of a GitHub request only a CI reconcile pass or a verify loop sends: a
// commit's check runs and check suites. A commit's statuses are the commit status recovery pass's
// to read (statusRecovery).
var ciRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/commits/[^/]+/(check-runs|check-suites)$`)

// deliveryReconcileRan is the line duty.Exclusive writes once a delivery reconcile pass has run.
var deliveryReconcileRan = []string{`msg="dispatch duty: leased pass ran"`, "lease=delivery-reconcile"}

// The server runs no CI reconcile pass and no verify loop: intake keeps each head's CI evidence,
// and only the commit status recovery pass reads a head's commit statuses from GitHub. The real
// binary, with NATS, a GitHub App whose every call goes to a loopback GitHub and a delivery
// reconcile every second, starts. After the first delivery reconcile pass:
//
//   - the server logged once that it recovers the commit statuses no event delivered, the status
//     pass's start line;
//   - GitHub was sent no request to a commit's check runs or check suites;
//   - the CI state bucket holds no key outside ci.ask., since no open head is stored for the
//     status pass to write a record of, and envoy_ci_evidence no key;
//   - no lease ci-verify was taken, by the log or by the record of served periods (duty_passes);
//     ci-reconcile is the status pass's lease, whose first pass is one interval after start;
//   - /healthz's github member names no ci_reconcile, names delivery_reconcile, and names
//     webhook_redelivery in a state other than off, since the server runs its webhook redelivery
//     sweep.
func TestTheServerStartsNoCIReconcile(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	ciState := testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: cievidence.BucketName})
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: ciEvidenceBucket})

	var (
		mu      sync.Mutex
		refused []string
	)
	github := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			if ciRead.MatchString(r.URL.Path) {
				mu.Lock()
				defer mu.Unlock()
				refused = append(refused, r.Method+" "+r.URL.Path)
			}
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			status, body := githubFakeAnswer(r)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		},
	})
	env := githubAppEnv(t, github)
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	process.waitForLog(t, 60*time.Second, deliveryReconcileRan...)

	if lines := process.logLines(`msg="dispatch: recovering the commit statuses no event delivered"`); len(lines) != 1 {
		t.Errorf("the server logged %d start lines of the commit status recovery pass, want one:\n%s", len(lines), process.Output.String())
	}
	mu.Lock()
	sent := slices.Clone(refused)
	mu.Unlock()
	if len(sent) > 0 {
		t.Errorf("GitHub was sent %q, requests only a CI reconcile pass or a verify loop sends", sent)
	}

	keys, err := ciState.Keys()
	if err != nil && !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("list the keys of %s: %v", cievidence.BucketName, err)
	}
	for _, key := range keys {
		if !strings.HasPrefix(key, "ci.ask.") {
			t.Errorf("%s holds %s, a key outside ci.ask.: the server wrote CI evidence", cievidence.BucketName, key)
		}
	}
	if writes := lastSequence(t, js, ciEvidenceBucket); writes != 0 {
		t.Errorf("%s's last sequence is %d: the server wrote CI evidence", ciEvidenceBucket, writes)
	}

	retired := []string{"ci-verify"}
	for _, lease := range retired {
		if lines := process.logLines("lease=" + lease); len(lines) > 0 {
			t.Errorf("the server took the lease %s:\n%s", lease, strings.Join(lines, "\n"))
		}
	}
	rows, err := database.Pool.Query(t.Context(), `select lease from duty_passes where split_part(lease, '/', 1) = any($1)`, retired)
	if err != nil {
		t.Fatalf("read duty_passes: %v", err)
	}
	served, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read duty_passes: %v", err)
	}
	if len(served) > 0 {
		t.Errorf("duty_passes records a period served under %q", served)
	}

	answer := process.readHealthz(t, testwait.Context(t))
	if _, named := answer.reads["delivery_reconcile"]; !named {
		t.Fatalf("/healthz's github member names no delivery_reconcile, so it is not the App's: %s", answer.body)
	}
	if sweep, named := answer.reads["webhook_redelivery"]; !named || sweep.State == "off" {
		t.Errorf("/healthz's github member names webhook_redelivery %t, in state %q; want it named and not off: %s", named, sweep.State, answer.body)
	}
	if _, named := answer.reads["ci_reconcile"]; named {
		t.Errorf("/healthz's github member names ci_reconcile: %s", answer.body)
	}
}

// lastSequence is the last sequence the stream of the KV bucket holds, 0 for a bucket never
// written.
func lastSequence(t *testing.T, js natsgo.JetStreamContext, bucket string) uint64 {
	t.Helper()
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read the stream of %s: %v", bucket, err)
	}
	return info.State.LastSeq
}

// The delivery reconcile reads a CI-results run a failed read left owed. The real binary starts
// with a GitHub App whose every call goes to a loopback GitHub, no NATS, so no intake hears of any
// run, no delivery settings, and a delivery reconcile every second. A project defaults to
// acme/results, and ci_results_runs_owed owes the read of one completed scheduled run of
// ci-results.yaml at main, as the intake owes one whose read failed, whose commit holds no spec
// directory and whose attempt ran no job, so a read of the run records it with no result.
// duty.Exclusive writes a delivery reconcile pass's line only once the whole pass has run, so when
// the first such line is written, that pass's repair of the CI-results runs is over: its read of
// the run is recorded in spec_check_run_reads, for the project, with the run's workflow, event and
// commit, and the run is owed no more. No pass lists the runs of either CI-results workflow: the
// fake refuses such a listing and the test fails naming it.
func TestTheDeliveryReconcileStillRecordsACIResultsRunOnceCIReconcileIsGone(t *testing.T) {
	t.Parallel()
	const (
		project    = "CIR"
		repository = "acme/results"
		runID      = 9001
		attempt    = 1
	)
	headSHA := strings.Repeat("c", 40)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ($1, 'CI results', 'alice', $2)`, project, repository); err != nil {
		t.Fatalf("seed the project that defaults to %s: %v", repository, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into ci_results_runs_owed (repository, run_id, attempt, owed_at, next_read_at)
		values ($1, $2, $3, now() - interval '1 minute', now() - interval '1 minute')`, repository, runID, attempt); err != nil {
		t.Fatalf("owe the read of run %d attempt %d of %s: %v", runID, attempt, repository, err)
	}

	created := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	run, err := json.Marshal(map[string]any{
		"id": runID, "run_attempt": attempt, "head_sha": headSHA, "head_branch": "main", "event": "schedule",
		"path": contracts.CIResultsPath, "status": "completed", "conclusion": "success",
		"created_at": created, "updated_at": created.Add(5 * time.Minute),
		"repository": map[string]any{"full_name": repository},
	})
	if err != nil {
		t.Fatalf("encode the run: %v", err)
	}
	runRead := fmt.Sprintf("/repos/%s/actions/runs/%d", repository, runID)
	var (
		mu    sync.Mutex
		asked []string
	)
	// GitHub as githubFakeAnswer gives it, with the run's own read. The commit's spec directory is
	// GitHub's 404 and the attempt's jobs an empty listing.
	github := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, r.Method+" "+r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			status, body := githubFakeAnswer(r)
			switch {
			case strings.HasPrefix(r.URL.Path, "/repos/"+repository+"/actions/workflows/"):
				t.Errorf("GitHub was asked %s %s: no pass lists a CI-results workflow's runs", r.Method, r.URL)
				status, body = http.StatusNotFound, `{"message":"Not Found"}`
			case r.URL.Path == runRead:
				status, body = http.StatusOK, string(run)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		},
	})
	env := githubAppEnv(t, github)
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "1s"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: env})
	process.waitHealthy(t)
	process.awaitLog(t, deliveryReconcileRan...)

	type storedRead struct{ project, workflowPath, event, headSHA, outcome string }
	var stored storedRead
	err = database.Pool.QueryRow(t.Context(), `
		select project_key, workflow_path, event, head_sha, outcome
		from spec_check_run_reads where repository = $1 and run_id = $2 and attempt = $3`,
		repository, runID, attempt).Scan(&stored.project, &stored.workflowPath, &stored.event, &stored.headSHA, &stored.outcome)
	if errors.Is(err, pgx.ErrNoRows) {
		mu.Lock()
		sent := slices.Clone(asked)
		mu.Unlock()
		t.Fatalf("no read of run %d attempt %d of %s is recorded after a delivery reconcile pass; GitHub was asked %q\n%s",
			runID, attempt, repository, sent, process.Output.String())
	}
	if err != nil {
		t.Fatalf("read the record of the read of run %d attempt %d of %s: %v", runID, attempt, repository, err)
	}
	want := storedRead{project: project, workflowPath: contracts.CIResultsPath, event: "schedule", headSHA: headSHA, outcome: "recorded"}
	if stored != want {
		t.Errorf("the record of the read of run %d attempt %d of %s = %+v, want %+v", runID, attempt, repository, stored, want)
	}
	var owed int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from ci_results_runs_owed`).Scan(&owed); err != nil {
		t.Fatalf("count the owed reads: %v", err)
	}
	if owed != 0 {
		t.Errorf("after the pass recorded the read, %d reads are owed, want none", owed)
	}
}

// dispatchRateScope is every scope a caller of Dispatch's own records a GitHub rate limit under:
// app, installation:<id>, the GraphQL scopes graphql and graphql:installation:<id>, and redelivery,
// the webhook redelivery sweep's own backoff (redeliver.Sweeper's rateLimited).
var dispatchRateScope = regexp.MustCompile(`^(app|installation:[0-9]+|graphql(:installation:[0-9]+)?|redelivery)$`)

// foreignRateScopes is each scope of scopes that no caller of Dispatch's own records a limit
// under, in order.
func foreignRateScopes(scopes []string) []string {
	return slices.DeleteFunc(slices.Clone(scopes), dispatchRateScope.MatchString)
}

// rateLimitScopes is the scope of every row of github_rate_limits, in order.
func rateLimitScopes(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select scope from github_rate_limits order by scope`)
	if err != nil {
		t.Fatalf("read github_rate_limits: %v", err)
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read github_rate_limits: %v", err)
	}
	return scopes
}

// Every row this server writes in github_rate_limits is under a scope of Dispatch's own
// (dispatchRateScope), and the one under redelivery is the webhook redelivery sweep's. The real
// binary, with NATS, the delivery settings and a GitHub that answers every request signed with the
// App's JWT with a secondary limit (403, Retry-After 60), runs for one delivery reconcile
// interval, whose pass meets that limit and records it under app. The sweep lists the App
// webhook's deliveries with the App's JWT too, so it meets the limit when its listing comes before
// the reconcile's record, and then strikes redelivery and logs that GitHub rate-limited it. A row
// under any other scope fails the test, naming the scope, and so does a row under redelivery the
// sweep did not log. The control plants a row under a scope of no caller's, which the check must
// name and nothing else.
func TestOnlyTheRedeliverySweepHoldsTheRedeliveryScope(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	_, natsURL := testnats.Start(t)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		// An App's JWT is three dot-separated parts; an installation token holds no dot.
		if bearer, signed := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); signed && strings.Count(bearer, ".") == 2 {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`)
			return
		}
		status, body := githubFakeAnswer(r)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}})
	env := githubAppEnv(t, github)
	env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = "2s"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	process.waitForLog(t, 60*time.Second, deliveryReconcileRan...)

	scopes := rateLimitScopes(t, database)
	if !slices.Contains(scopes, "app") {
		t.Errorf("github_rate_limits holds %q, no row under app: the delivery reconcile met no limit, so the test read nothing:\n%s", scopes, process.Output.String())
	}
	if slices.Contains(scopes, "redelivery") {
		process.waitForLog(t, 30*time.Second, `msg="webhook redelivery rate-limited by GitHub"`)
	}
	for _, scope := range foreignRateScopes(scopes) {
		t.Errorf("github_rate_limits holds a row under %s, a scope no caller of Dispatch's own writes", scope)
	}

	const planted = "planted"
	if err := ratelimit.New(database.Pool).Record(t.Context(), planted, time.Minute); err != nil {
		t.Fatalf("plant a limit under %s: %v", planted, err)
	}
	if foreign := foreignRateScopes(rateLimitScopes(t, database)); !slices.Equal(foreign, []string{planted}) {
		t.Errorf("control: with a row planted under %s the check names %q, want that scope alone", planted, foreign)
	}
}

func TestResolveBootConfigFencesHeaderIdentityToTrustedLocalHarnesses(t *testing.T) {
	t.Parallel()
	withoutAcknowledgement := headerIdentityEnvironment(map[string]string{
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "",
	})
	if _, err := resolveBootConfig(envGetter(withoutAcknowledgement)); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_IDENTITY_HEADER_TRUSTED=1") {
		t.Fatalf("header identity without acknowledgement: err = %v, want a refusal naming DISPATCH_IDENTITY_HEADER_TRUSTED", err)
	}
	if _, err := resolveBootConfig(envGetter(headerIdentityEnvironment(nil))); err != nil {
		t.Fatalf("acknowledged header identity: %v", err)
	}
	for name, value := range map[string]string{
		"DISPATCH_SIGNIN_ISSUER":        "https://issuer.example/pool",
		"DISPATCH_SIGNIN_CLIENT_ID":     "dispatch-client",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "client-secret",
		"DISPATCH_SIGNIN_GROUP":         "dispatch-members",
		"DISPATCH_SIGNIN_DOMAIN":        "example.com",
	} {
		if _, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{name: value}))); err == nil ||
			!strings.Contains(err.Error(), name) ||
			!strings.Contains(err.Error(), "header identity and Google sign-in cannot share a deployment") {
			t.Errorf("header identity with %s: err = %v, want a refusal naming the setting and why it cannot share a deployment", name, err)
		}
	}
}

func TestDevSignInRefusesTheSignInSettings(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/pool", "DISPATCH_SIGNIN_CLIENT_ID": "c",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "s", "DISPATCH_SIGNIN_GROUP": "g",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_* must be unset") {
		t.Fatalf("dev sign-in with the sign-in settings: err = %v, want a refusal", err)
	}
	// A complete domain set passes every sign-in check, and the fence refuses it.
	_, err = resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com", "DISPATCH_SIGNIN_CLIENT_ID": "c",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "s", "DISPATCH_SIGNIN_DOMAIN": "example.com",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_* must be unset") {
		t.Fatalf("dev sign-in with the domain sign-in settings: err = %v, want the fence's refusal", err)
	}
	// A domain on its own is a partial set, refused before the fence.
	_, err = resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_DOMAIN set") {
		t.Fatalf("dev sign-in with DISPATCH_SIGNIN_DOMAIN: err = %v, want a refusal naming it", err)
	}
}

func TestResolveBootConfigDisablesNATS(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_NATS_DISABLED":           "1",
	}))
	if err != nil {
		t.Fatalf("resolve boot config: %v", err)
	}
	if !boot.NATSDisabled {
		t.Fatal("DISPATCH_NATS_DISABLED=1 did not disable NATS")
	}
}

func TestResolveBootConfigDefaultsAndValidatesEnvoyURL(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "t",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
	}

	boot, err := resolveBootConfig(envGetter(base))
	if err != nil || boot.EnvoyURL != "http://127.0.0.1:9020" {
		t.Fatalf("default: boot=%#v err=%v", boot, err)
	}

	withURL := map[string]string{}
	for key, value := range base {
		withURL[key] = value
	}
	withURL["ENVOY_URL"] = "http://envoy.internal:9020/"
	if boot, err := resolveBootConfig(envGetter(withURL)); err != nil || boot.EnvoyURL != "http://envoy.internal:9020" {
		t.Fatalf("explicit: boot=%#v err=%v", boot, err)
	}

	withURL["ENVOY_URL"] = "envoy.internal:9020"
	if _, err := resolveBootConfig(envGetter(withURL)); err == nil || !strings.Contains(err.Error(), "ENVOY_URL") {
		t.Fatalf("invalid: err = %v", err)
	}
}

// The credential-request UI feature is off by default (no broker URL configured), and
// resolveBootConfig must not require a token when the URL is unset.
func TestResolveBootConfigLeavesAgentSecretsOffByDefault(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
	}))
	if err != nil || boot.AgentSecretsURL != "" || boot.AgentSecretsTokenFile != "" {
		t.Fatalf("boot=%#v err=%v, want the feature off", boot, err)
	}
}

func TestResolveBootConfigAcceptsAgentSecretsURLAndTokenFile(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(map[string]string{
		"DATABASE_URL":                              "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":                      "agent-token",
		"DISPATCH_IDENTITY":                         "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "1",
		"DISPATCH_AGENT_SECRETS_URL":                "https://broker.internal/",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": " /var/run/secrets/broker/token ",
	}))
	if err != nil {
		t.Fatalf("resolve boot config: %v", err)
	}
	if boot.AgentSecretsURL != "https://broker.internal" {
		t.Fatalf("AgentSecretsURL = %q, want the trailing slash trimmed", boot.AgentSecretsURL)
	}
	// The path is not read at boot: the client reads it on each call, since a projected token
	// rotates, and in the cluster the file is there before the first call either way.
	if boot.AgentSecretsTokenFile != "/var/run/secrets/broker/token" {
		t.Fatalf("AgentSecretsTokenFile = %q, want the trimmed path", boot.AgentSecretsTokenFile)
	}
}

// DISPATCH_AGENT_SECRETS_URL must be an absolute http(s) URL with no path, matching the
// ENVOY_URL check but additionally refusing a path component: the broker's client builds every
// call by appending a fixed path to this base.
func TestResolveBootConfigRejectsAgentSecretsURLWithPathOrBadScheme(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"DATABASE_URL":                              "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":                      "agent-token",
		"DISPATCH_IDENTITY":                         "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "1",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
	}
	for _, badURL := range []string{"broker.internal:9090", "https://broker.internal/v1"} {
		env := map[string]string{}
		for key, value := range base {
			env[key] = value
		}
		env["DISPATCH_AGENT_SECRETS_URL"] = badURL
		if _, err := resolveBootConfig(envGetter(env)); err == nil || !strings.Contains(err.Error(), "DISPATCH_AGENT_SECRETS_URL") {
			t.Fatalf("URL=%q: err = %v, want a DISPATCH_AGENT_SECRETS_URL rejection", badURL, err)
		}
	}
}

// Both DISPATCH_AGENT_SECRETS_URL refusals - a shape refusal (a path, or a value that does not
// parse) and the dev sign-in's refusal of a remote broker - name a clean URL as it is and any
// other value as redact.NotPrinted: escapes, a control byte. User info, an "@" past the host and a
// query are refused before either, by the setting alone (agentSecretsURLRefusal).
func TestResolveBootConfigRefusesAgentSecretsURLWithoutNamingItsCredential(t *testing.T) {
	t.Parallel()
	shape := func(brokerURL string) settingValues {
		return envGetter(map[string]string{
			"DATABASE_URL":                              "postgres://dispatch",
			"DISPATCH_AGENT_TOKEN":                      "agent-token",
			"DISPATCH_IDENTITY":                         "header:X-Dispatch-User",
			"DISPATCH_IDENTITY_HEADER_TRUSTED":          "1",
			"DISPATCH_AGENT_SECRETS_URL":                brokerURL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
		})
	}
	remote := func(brokerURL string) settingValues {
		return devSignInEnvironment(map[string]string{
			"DISPATCH_AGENT_SECRETS_URL":                brokerURL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
		})
	}
	for name, row := range map[string]struct {
		env  settingValues
		want string
	}{
		"a clean path":                     {shape("https://broker.example.com/v1"), `DISPATCH_AGENT_SECRETS_URL="https://broker.example.com/v1"`},
		"a clean remote broker":            {remote("https://broker.example.com"), `DISPATCH_AGENT_SECRETS_URL="https://broker.example.com"`},
		"a path":                           {shape("https://tokuser9f3:hunter2pw@broker.example.com/v1?token=qtok77"), "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a user name or a password"},
		"a remote broker":                  {remote("https://tokuser9f3:hunter2pw@broker.example.com?token=qtok77"), "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a user name or a password"},
		"an '@' in a query value":          {shape("https://broker.example.com/?password=hunter@2pwSECRET"), `DISPATCH_AGENT_SECRETS_URL cannot be read: an "@" stands after its host`},
		"a remote broker, '@' in a query":  {remote("https://broker.example.com?a=1&token=qtok@77SECRET&b=2"), `DISPATCH_AGENT_SECRETS_URL cannot be read: an "@" stands after its host`},
		"a literal '@' and an escaped one": {shape("https://ada@corp.example:hunter2pw%40127.0.0.1:1"), `DISPATCH_AGENT_SECRETS_URL="` + redact.NotPrinted + `"`},
		"a double-escaped '@'":             {shape("https://tokuser9f3:hunter2pw%2540broker.example.com"), `DISPATCH_AGENT_SECRETS_URL="` + redact.NotPrinted + `"`},
		"a newline forging a line":         {shape("https://broker.example.com\nFORGED"), `DISPATCH_AGENT_SECRETS_URL="` + redact.NotPrinted + `"`},
	} {
		_, err := resolveBootConfig(row.env)
		if err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: err = %v, want a refusal naming %s", name, err, row.want)
			continue
		}
		for _, secret := range []string{"tokuser9f3", "hunter2pw", "qtok", "2pwSECRET", "77SECRET", "ada@corp", "2540", "FORGED"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: refusal %q names %q", name, err, secret)
			}
		}
	}
}

// A DISPATCH_AGENT_SECRETS_URL with no path that carries a credential booted, and Dispatch logged
// it in every failed introspection, since net/http masks a password but not a user name or a
// query: a made-up token as the user name, as a password, in the query, after an "@" past the host,
// and in the fragment. Each is refused now by the setting alone, before anything connects.
func TestResolveBootConfigRefusesACredentialInAgentSecretsURLByTheSettingAlone(t *testing.T) {
	t.Parallel()
	const token = "madeUpBrokerToken0123"
	for name, row := range map[string]struct{ brokerURL, want string }{
		"a token as the user name": {"http://" + token + "@127.0.0.1:1", "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a user name or a password, which the broker's URL has none of"},
		"a token as the password":  {"http://dispatch:" + token + "@127.0.0.1:1", "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a user name or a password, which the broker's URL has none of"},
		"a token in the query":     {"http://127.0.0.1:1?token=" + token, "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a query or a fragment, which the broker's URL has none of"},
		"an @ past the host":       {"http://127.0.0.1:1?" + token + "@broker.invalid", `DISPATCH_AGENT_SECRETS_URL cannot be read: an "@" stands after its host`},
		"a token in the fragment":  {"http://127.0.0.1:1#" + token, "DISPATCH_AGENT_SECRETS_URL cannot be read: it holds a query or a fragment, which the broker's URL has none of"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolveBootConfig(envGetter(map[string]string{
				"DATABASE_URL":                              "postgres://dispatch",
				"DISPATCH_AGENT_TOKEN":                      "agent-token",
				"DISPATCH_IDENTITY":                         "header:X-Dispatch-User",
				"DISPATCH_IDENTITY_HEADER_TRUSTED":          "1",
				"DISPATCH_AGENT_SECRETS_URL":                row.brokerURL,
				"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
			}))
			if err == nil || !strings.HasPrefix(err.Error(), row.want) {
				t.Fatalf("resolveBootConfig = %v, want %q", err, row.want)
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("the refusal %q holds part of the token", err)
			}
		})
	}
}

// Dispatch's shape refusals of a URL setting print the value through redact.URL, so a credential
// in a value no credential refusal can read (one with no http scheme, written <name>:<secret>@<host>,
// where net/url finds an opaque part and no user) prints in none: ENVOY_URL and the embeddings and
// chat endpoints. Each still names its setting.
func TestDispatchsURLRefusalsPrintNoCredential(t *testing.T) {
	t.Parallel()
	const secret = "madeUpEndpointSecret0123"
	at := "@"
	_, envoyErr := resolveBootConfig(envGetter(map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"ENVOY_URL":                        "dispatch:" + secret + at + "envoy.invalid:9020",
	}))
	_, embedErr := resolveAzureEmbedder(envGetter(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "embed:" + secret + at + "resource.openai.azure.com/models"}))
	_, chatErr := chatEndpoint(envGetter(map[string]string{"DISPATCH_CHAT_ENDPOINT": "chat:" + secret + at + "chat.example/v1"}), "DISPATCH_CHAT_ENDPOINT", "endpoint")
	for setting, err := range map[string]error{"ENVOY_URL=": envoyErr, "DISPATCH_AZURE_EMBED_ENDPOINT=": embedErr, "DISPATCH_CHAT_ENDPOINT=": chatErr} {
		if err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("the refusal = %v, want one naming %s", err, setting)
			continue
		}
		if strings.Contains(err.Error(), secret[:10]) {
			t.Errorf("the refusal %q holds part of the secret", err)
		}
	}
}

// ENVOY_URL, the three model endpoints and DISPATCH_GITHUB_API_BASE refuse a user name, a
// password, an "@" past the host, a query and a fragment, each by the setting alone, as
// DISPATCH_AGENT_SECRETS_URL does (credentialURLRefusal): each URL booted with any of them, and
// Dispatch's clients printed it in their errors, which reach the API's answers (the listener
// client's 503 and 502, the GitHub App client's 502) and, for the GitHub base, the GitHub read
// record /healthz serves. A made-up token stands in each.
func TestDispatchsURLSettingsRefuseACredentialByTheSettingAlone(t *testing.T) {
	t.Parallel()
	const token = "madeUpURLToken0123"
	at := "@"
	shapes := map[string]struct{ value, refusal string }{
		"a token as the user name": {"https://" + token + at + "host.example/v1", "it holds a user name or a password"},
		"a token as the password":  {"https://dispatch:" + token + at + "host.example/v1", "it holds a user name or a password"},
		"an @ past the host":       {"https://host.example/" + token + at + "other.example/v1", natsurl.UserinfoPastHostReason},
		"a token in the query":     {"https://host.example/v1?key=" + token, "it holds a query or a fragment"},
		"a token in the fragment":  {"https://host.example/v1#" + token, "it holds a query or a fragment"},
	}
	settings := map[string]func(value string) map[string]string{
		"ENVOY_URL": func(value string) map[string]string {
			return signInEnvironment(map[string]string{"ENVOY_URL": value})
		},
		"DISPATCH_AZURE_EMBED_ENDPOINT": func(value string) map[string]string {
			return azureEmbedEnvironment(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": value})
		},
		"DISPATCH_AZURE_CHAT_ENDPOINT": func(value string) map[string]string {
			return azureChatEnvironment(map[string]string{"DISPATCH_AZURE_CHAT_ENDPOINT": value})
		},
		"DISPATCH_CHAT_ENDPOINT": func(value string) map[string]string {
			return endpointChatEnvironment(map[string]string{"DISPATCH_CHAT_ENDPOINT": value})
		},
		"DISPATCH_GITHUB_API_BASE": func(value string) map[string]string {
			return signInEnvironment(map[string]string{"DISPATCH_GITHUB_API_BASE": value})
		},
	}
	for setting, environment := range settings {
		for shape, row := range shapes {
			t.Run(setting+"/"+shape, func(t *testing.T) {
				_, err := resolveBootConfig(envGetter(environment(row.value)))
				if err == nil || !strings.HasPrefix(err.Error(), setting+" cannot be read: "+row.refusal) {
					t.Fatalf("resolveBootConfig = %v, want a refusal by %s: %s", err, setting, row.refusal)
				}
				if strings.Contains(err.Error(), token[:10]) {
					t.Errorf("the refusal %q holds part of the token", err)
				}
			})
		}
	}
}

// redeliver-webhooks reads DISPATCH_GITHUB_API_BASE too, and refuses a credential in it by the
// setting alone before it opens the database or connects to NATS: the DATABASE_URL here names a
// database that does not exist, which the run never reaches. A made-up token stands in the base.
func TestRedeliverWebhooksRefusesACredentialInTheGitHubAPIBase(t *testing.T) {
	t.Parallel()
	const token = "madeUpGitHubToken0123"
	at := "@"
	for name, base := range map[string]string{
		"a user name and a token":  "https://ghuser:" + token + at + "ghe.invalid/api/v3",
		"a token as the user name": "https://" + token + at + "ghe.invalid/api/v3",
		"a token in the query":     "https://ghe.invalid/api/v3?access_token=" + token,
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			code := redeliverWebhooks(t.Context(), []string{"--since", "1h"}, envGetter(map[string]string{
				"DATABASE_URL":             "postgres://dispatch@127.0.0.1:1/nonexistent",
				"DISPATCH_GITHUB_API_BASE": base,
			}), &out)
			if code != 2 || !strings.HasPrefix(out.String(), "redeliver-webhooks: DISPATCH_GITHUB_API_BASE cannot be read: ") {
				t.Fatalf("redeliverWebhooks = %d, %q; want 2 and the refusal by DISPATCH_GITHUB_API_BASE", code, out.String())
			}
			if strings.Contains(out.String(), token[:10]) {
				t.Errorf("the output %q holds part of the token", out.String())
			}
		})
	}
}

// With DISPATCH_DEV_SIGNIN=1 the fence that holds the database to this machine parses DATABASE_URL
// before the store opens it. A DSN pgdsn refuses (a password holding an "@", or digits and a "/",
// which pgx reads as the host or the port) is refused first, by the setting alone, and one pgx
// cannot parse (a keyword DSN's `password = <secret>`, a password holding an escaped space) is
// named through pgdsn.ConnectError, never by pgx's text, which quotes the DSN. Each password is
// made up and built from parts.
func TestDevSignInRefusesADatabaseURLPrintingNoPartOfItsPassword(t *testing.T) {
	t.Parallel()
	at := "@"
	for name, row := range map[string]struct{ dsn, want string }{
		"a password holding an @": {"postgres://dispatch:madeuphead0123" + at + "zqtail0123" + at + "127.0.0.1:5432/dispatch",
			`DATABASE_URL cannot be read: it holds an "@" after its user name and password`},
		"digits and a / in the password": {"postgres://dispatch:48213579/zqtail0123" + at + "127.0.0.1:5432/dispatch",
			`DATABASE_URL cannot be read: it holds an "@" after its user name and password`},
		"spaces around password's =": {"host=127.0.0.1 user=dispatch password = zqsecret0123 dbname=dispatch sslmode=requir",
			"connect to Postgres: DATABASE_URL cannot be parsed as a Postgres DSN"},
		"an escaped space in the password": {`host=127.0.0.1 password=zqhead\ zqtail0123 sslmode=bogus`,
			"connect to Postgres: DATABASE_URL cannot be parsed as a Postgres DSN"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DATABASE_URL": row.dsn}))
			if err == nil || !strings.HasPrefix(err.Error(), row.want) {
				t.Fatalf("resolveBootConfig = %v, want %q", err, row.want)
			}
			for _, part := range []string{"madeuphead", "zqtail", "zqsecret", "zqhead", "48213579"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("the refusal %q holds %q of the password", err, part)
				}
			}
		})
	}
}

// A broker URL with no token file must refuse to boot rather than construct a client that
// authenticates with an empty bearer.
func TestResolveBootConfigRequiresTheAccountTokenFileWhenAgentSecretsURLSet(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(envGetter(map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_AGENT_SECRETS_URL":       "https://broker.internal",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE") {
		t.Fatalf("err = %v, want a refusal naming DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", err)
	}
}

// TestDispatchReadsItsProofOrigins: DISPATCH_PROOF_ORIGINS adds origins a broker token's proof may
// name to DISPATCH_SERVER_URL's, and so does DISPATCH_SERVED_ORIGINS, after them, and they reach
// the verifier main builds: brokerTokenVerifier, from resolveBootConfig and the server URL
// loadEnvoyConfig reads. A value of production's shape, which lists DISPATCH_SERVER_URL's origin
// again beside the in-cluster one, starts Dispatch with the two: a proof signed for either is
// accepted, and one for an origin neither setting names is refused. A served address is accepted
// too, under any Host, and a former address (DISPATCH_FORMER_ORIGINS) is refused as an origin no
// setting names is (c-l-served 4). Unset, DISPATCH_SERVER_URL's origin is the only one. An entry
// with a path, and one with another scheme, each refuse the start naming it.
func TestDispatchReadsItsProofOrigins(t *testing.T) {
	t.Parallel()
	const (
		public    = "https://dispatch.example"
		inCluster = "http://dispatch.internal.example:8766"
		elsewhere = "https://dispatch.elsewhere.example"
		served    = "https://b.example.test"
		former    = "https://old.example.test"
		route     = "/api/v1/whoami"
		token     = "a-session-token-the-broker-issued"
	)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_proof_origins",
		Person:       "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{"INFRA"},
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	accountToken := writeFile(t, "account-token", "dispatchs-own-account-token")
	// start is what main does with values: the boot config, the server URL, the verifier.
	start := func(t *testing.T, values map[string]string) ([]string, *ciphertoken.Verifier) {
		t.Helper()
		values["DISPATCH_SERVER_URL"] = public
		values["DISPATCH_AGENT_SECRETS_URL"] = broker.Server.URL
		values["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = accountToken
		env := bootEnvironment(values)
		boot, err := resolveBootConfig(env)
		if err != nil {
			t.Fatalf("resolve boot config: %v", err)
		}
		envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{CWD: t.TempDir(), HomeDir: envoyJSONHome(t)})
		if err != nil {
			t.Fatalf("load envoy config: %v", err)
		}
		serverURL := envoyConfig.Dispatch.ServerURL
		verifier, err := brokerTokenVerifier(boot, storetest.Open(t), serverURL)
		if err != nil {
			t.Fatalf("build the broker token verifier: %v", err)
		}
		return proofOrigins(serverURL, boot.ProofOrigins, boot.ServedOrigins), verifier
	}
	verify := func(t *testing.T, verifier *ciphertoken.Verifier, origin string) error {
		t.Helper()
		_, err := verifier.Verify(t.Context(), caller.Signed(t, http.MethodGet, origin+route, token))
		return err
	}

	t.Run("production's shape", func(t *testing.T) {
		origins, verifier := start(t, map[string]string{"DISPATCH_PROOF_ORIGINS": " " + public + " , " + inCluster + " "})
		if !slices.Equal(origins, []string{public, inCluster}) {
			t.Fatalf("the verifier's origins are %q, want %q and %q, each once", origins, public, inCluster)
		}
		for _, origin := range []string{public, inCluster} {
			if err := verify(t, verifier, origin); err != nil {
				t.Errorf("a proof for %s was refused: %v", origin, err)
			}
		}
		if err := verify(t, verifier, elsewhere); !errors.Is(err, ciphertoken.ErrProofInvalid) {
			t.Errorf("a proof for %s, which no setting names, answered %v, want ErrProofInvalid", elsewhere, err)
		}
	})

	t.Run("a served address and a former one", func(t *testing.T) {
		origins, verifier := start(t, map[string]string{
			"DISPATCH_PROOF_ORIGINS":  inCluster + "," + served,
			"DISPATCH_SERVED_ORIGINS": served,
			"DISPATCH_FORMER_ORIGINS": former,
		})
		if !slices.Equal(origins, []string{public, inCluster, served}) {
			t.Fatalf("the verifier's origins are %q, want %q, %q and the served %q, each once", origins, public, inCluster, served)
		}
		for _, origin := range []string{public, inCluster, served} {
			if err := verify(t, verifier, origin); err != nil {
				t.Errorf("a proof for %s was refused: %v", origin, err)
			}
		}
		atAnotherHost := caller.Signed(t, http.MethodGet, served+route, token)
		atAnotherHost.Host = "dispatch.internal.example:8766"
		if _, err := verifier.Verify(t.Context(), atAnotherHost); err != nil {
			t.Errorf("a proof for the served %s, sent under the in-cluster Host, was refused: %v", served, err)
		}
		for _, origin := range []string{former, elsewhere} {
			if err := verify(t, verifier, origin); !errors.Is(err, ciphertoken.ErrProofInvalid) {
				t.Errorf("a proof for %s, a former address or one no setting names, answered %v, want ErrProofInvalid", origin, err)
			}
		}
	})

	t.Run("a served address alone", func(t *testing.T) {
		origins, verifier := start(t, map[string]string{"DISPATCH_SERVED_ORIGINS": served})
		if !slices.Equal(origins, []string{public, served}) {
			t.Fatalf("the verifier's origins are %q, want %q and the served %q", origins, public, served)
		}
		if err := verify(t, verifier, served); err != nil {
			t.Errorf("a proof for the served %s, with no DISPATCH_PROOF_ORIGINS, was refused: %v", served, err)
		}
	})

	t.Run("unset", func(t *testing.T) {
		origins, verifier := start(t, map[string]string{})
		if !slices.Equal(origins, []string{public}) {
			t.Fatalf("the verifier's origins are %q, want DISPATCH_SERVER_URL's %q alone", origins, public)
		}
		if err := verify(t, verifier, public); err != nil {
			t.Errorf("a proof for DISPATCH_SERVER_URL's origin was refused: %v", err)
		}
		if err := verify(t, verifier, inCluster); !errors.Is(err, ciphertoken.ErrProofInvalid) {
			t.Errorf("unset, a proof for %s answered %v, want ErrProofInvalid", inCluster, err)
		}
	})

	t.Run("an entry that is no origin", func(t *testing.T) {
		for entry, naming := range map[string]string{
			inCluster + "/dispatch":           `DISPATCH_PROOF_ORIGINS entry 2 of 2 is "` + inCluster + `/dispatch"`,
			"ftp://dispatch.internal.example": `DISPATCH_PROOF_ORIGINS entry 2 of 2 is "` + redact.NotPrinted + `"`,
		} {
			refusedWith(t, map[string]string{"DISPATCH_PROOF_ORIGINS": public + "," + entry}, naming)
		}
	})
}

// The issuer and the audience are one setting in two variables: half of it is a
// misconfiguration a deployment must not boot with, and neither means the server
// verifies no service-account token at all.
func TestResolveBootConfigRequiresBothOIDCVariables(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"DATABASE_URL":                     "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":             "agent-token",
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
	}
	env := func(overrides map[string]string) settingValues {
		values := map[string]string{}
		for key, value := range base {
			values[key] = value
		}
		for key, value := range overrides {
			values[key] = value
		}
		return envGetter(values)
	}

	boot, err := resolveBootConfig(env(nil))
	if err != nil || boot.OIDCIssuer != "" || boot.OIDCAudience != "" {
		t.Fatalf("unset: boot=%#v err=%v", boot, err)
	}

	_, err = resolveBootConfig(env(map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_OIDC_AUDIENCE") {
		t.Fatalf("issuer alone: err = %v, want one naming DISPATCH_OIDC_AUDIENCE", err)
	}

	_, err = resolveBootConfig(env(map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_OIDC_ISSUER") {
		t.Fatalf("audience alone: err = %v, want one naming DISPATCH_OIDC_ISSUER", err)
	}

	boot, err = resolveBootConfig(env(map[string]string{
		"DISPATCH_OIDC_ISSUER":   "https://oidc.example",
		"DISPATCH_OIDC_AUDIENCE": "dispatch",
	}))
	if err != nil || boot.OIDCIssuer != "https://oidc.example" || boot.OIDCAudience != "dispatch" {
		t.Fatalf("both: boot=%#v err=%v", boot, err)
	}
}

func TestDispatchHandlerReportsDisabledNATS(t *testing.T) {
	t.Parallel()
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if nats, found := health["nats"]; !found || nats != nil {
		t.Fatalf("healthz nats = %#v, want null", nats)
	}
	if missing, found := health["missing_streams"]; !found || missing != nil {
		t.Fatalf("healthz missing_streams = %#v (present %t), want null", missing, found)
	}
}

// A process whose NATS is not connected serves every request that does not need the bus, so the
// probe answers 200 with `ok` true and reports the disconnected bus as `nats: false`. Failing
// the probe when the bus disconnects would take every process out of service at once.
func TestDispatchHandlerReportsDisconnectedNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: &bus.Client{}, presence: newStreamPresence(streamUnknown)}, nil, nil, "", nil, nil, issuers{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.Code != http.StatusOK || health["ok"] != true {
		t.Fatalf("healthz with NATS disconnected = %d %v, want 200 with ok true", response.Code, health)
	}
	if nats, ok := health["nats"].(bool); !ok || nats {
		t.Fatalf("healthz nats = %#v, want false", health["nats"])
	}
	if missing, found := health["missing_streams"]; !found || missing != nil {
		t.Fatalf("healthz missing_streams = %#v (present %t), want null", missing, found)
	}
}

// The cached stream reading changes just its own field: the database still decides readiness
// even if NATS is disabled or the notification stream is absent.
func TestHealthzNamesAMissingStream(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct {
		name     string
		presence *streamPresence
		want     string
	}{
		{"NATS disabled", nil, "null"},
		{"unknown", newStreamPresence(streamUnknown), "null"},
		{"present", newStreamPresence(streamPresent), "[]"},
		{"missing", newStreamPresence(streamMissing), `["ENVOY_NOTIFICATIONS"]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var client *bus.Client
			if row.presence != nil {
				client = &bus.Client{}
			}
			for _, db := range []struct {
				store  *store.Store
				status int
				ok     string
			}{{database, http.StatusOK, "true"}, {nil, http.StatusServiceUnavailable, "false"}} {
				response := httptest.NewRecorder()
				handler := dispatchHandler(http.NewServeMux(), metrics.New(), db.store, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: client, presence: row.presence}, nil, nil, "", nil, nil, issuers{}, nil)
				handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
				var body map[string]json.RawMessage
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if response.Code != db.status || string(body["ok"]) != db.ok || string(body["missing_streams"]) != row.want {
					t.Errorf("/healthz = %d %s, want %d, ok %s, missing_streams %s", response.Code, response.Body, db.status, db.ok, row.want)
				}
			}
		})
	}
}

func TestTheStreamMetricFollowsPresence(t *testing.T) {
	t.Parallel()
	const family = "envoy_dispatch_nats_stream_missing"
	presence := newStreamPresence(streamUnknown)
	registry := metrics.New()
	registerStreamMetric(registry, presence)
	disabled := metrics.New()
	registerStreamMetric(disabled, nil)
	for _, row := range []struct {
		name     string
		state    streamState
		registry *metrics.Registry
		want     string
	}{
		{"unknown", streamUnknown, registry, ""},
		{"missing", streamMissing, registry, family + "{stream=\"ENVOY_NOTIFICATIONS\"} 1\n"},
		{"present", streamPresent, registry, family + "{stream=\"ENVOY_NOTIFICATIONS\"} 0\n"},
		{"unknown again", streamUnknown, registry, ""},
		{"NATS disabled", streamUnknown, disabled, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			presence.current.Store(uint32(row.state))
			response := httptest.NewRecorder()
			row.registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			body := response.Body.String()
			registered := strings.Contains(body, "# TYPE "+family+" gauge\n")
			if registered != (row.registry == registry) {
				t.Errorf("gauge registered = %t: %s", registered, body)
			}
			var samples strings.Builder
			for line := range strings.Lines(body) {
				if strings.HasPrefix(line, family) {
					samples.WriteString(line)
				}
			}
			if got := samples.String(); got != row.want {
				t.Errorf("stream metric sample = %q, want %q", got, row.want)
			}
		})
	}
}

// untouchedFiles is a file store any call on which panics: its methods are the nil interface's.
type untouchedFiles struct{ files.Store }

// /livez answers 204 with no body and asks no dependency anything: with no database, no NATS
// client and a file store any call on which panics, it still answers, and the router behind it is
// never reached. It is what the liveness and startup probes ask, which must not wait on or fail
// with a dependency.
func TestDispatchHandlerLivezAnswersWithoutDependencies(t *testing.T) {
	t.Parallel()
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the router served %s %s", r.Method, r.URL.Path)
	})
	response := httptest.NewRecorder()
	dispatchHandler(router, metrics.New(), nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("GET /livez status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if response.Body.Len() != 0 {
		t.Fatalf("GET /livez body = %q, want none", response.Body.String())
	}
}

// A scrape of /metrics reads the process's registry, not the router: the router answers every
// path it does not know with the dashboard's HTML shell, so a scraper would otherwise collect a
// page instead of the outbox's publish failures.
func TestDispatchHandlerServesMetrics(t *testing.T) {
	t.Parallel()
	router := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>dispatch</title>")
	})
	registry := metrics.New()
	failures := registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Destinations of an outbox publish attempt that did not reach NATS")
	failures.Inc([2]string{"reason", "denied"})

	response := httptest.NewRecorder()
	dispatchHandler(router, registry, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want %d", response.Code, http.StatusOK)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("GET /metrics content type = %q, want the Prometheus exposition format's", contentType)
	}
	if body := response.Body.String(); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 1`) {
		t.Fatalf("GET /metrics body = %q, want the outbox's publish failures in it", body)
	}
}

// /healthz reports the file store beside the database and NATS: null where no bucket is
// configured, true where the bucket answers, and false where it does not, so a wrong grant shows
// on the health page and not only as failed uploads. The bucket never decides `ok`: the load
// balancer would replace the one task, taking documents and asks down with the files.
func TestDispatchHandlerReportsTheFileStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probe := func(store files.Store) (int, map[string]any) {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, store, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		return response.Code, health
	}
	if status, health := probe(nil); health["files"] != nil || status != http.StatusOK {
		t.Fatalf("healthz with no store: status %d, files %#v, want 200 and null", status, health["files"])
	}
	reachable := filestest.NewMemory()
	if status, health := probe(reachable); health["files"] != true || status != http.StatusOK {
		t.Fatalf("healthz with a reachable store: status %d, files %#v, want 200 and true", status, health["files"])
	}
	unreachable := filestest.NewMemory()
	unreachable.SetFailure(errors.New("bucket unreachable"))
	status, health := probe(unreachable)
	if health["files"] != false || health["ok"] != true || status != http.StatusOK {
		t.Fatalf("healthz with an unreachable store: status %d, ok %#v, files %#v, want 200 ok with files false", status, health["ok"], health["files"])
	}
}

// /healthz reports each OIDC issuer the process discovers in the background: null where none is
// configured, false until its discovery document has been read, true after. Neither decides `ok`:
// a process whose issuer is down still serves agents and the people whose confirmation stands.
func TestDispatchHandlerReportsEachIssuersDiscovery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probe := func(configured issuers) (int, map[string]any) {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, configured, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		return response.Code, health
	}
	if status, health := probe(issuers{}); status != http.StatusOK || health["signin"] != nil || health["service_tokens"] != nil {
		t.Fatalf("healthz with no issuer configured: %d %v, want 200 with signin and service_tokens null", status, health)
	}
	signInIssuer, serviceTokenIssuer := oidctest.New(t), oidctest.New(t)
	signInIssuer.EnableCodeFlow(signInIssuer.PublishKey(t, "signing-key"), "dispatch-client", "client-secret")
	serviceTokenIssuer.PublishKey(t, "signing-key")
	configured := issuers{
		signIn:        oidc.NewCodeFlow(signInIssuer.URL(), "dispatch-client", "client-secret", "", oidc.WithWaitArm(testwait.BoundArm(t))),
		serviceTokens: oidc.NewLazyVerifier(serviceTokenIssuer.URL(), "dispatch", oidc.WithWaitArm(testwait.BoundArm(t))),
	}
	if status, health := probe(configured); status != http.StatusOK || health["ok"] != true || health["signin"] != false || health["service_tokens"] != false {
		t.Fatalf("healthz before either issuer is discovered: %d %v, want 200 ok with signin and service_tokens false", status, health)
	}
	if err := configured.signIn.Discover(context.Background()); err != nil {
		t.Fatalf("discover the sign-in issuer: %v", err)
	}
	if err := configured.serviceTokens.Discover(context.Background()); err != nil {
		t.Fatalf("discover the service-account token issuer: %v", err)
	}
	if status, health := probe(configured); status != http.StatusOK || health["signin"] != true || health["service_tokens"] != true {
		t.Fatalf("healthz once both issuers are discovered: %d %v, want 200 with signin and service_tokens true", status, health)
	}
}

// /healthz names what is deployed, for a deploy check to compare with what was meant to be:
// the commit the image build stamped, and the highest migration the database has applied. The
// schema version is the database's, read per probe, never the binary's own list: a row a later
// image applied shows up at once, which is the only reading under which comparing it with a
// commit's migrations tests anything.
func TestHealthzReportsTheBuildCommitAndTheAppliedSchemaVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, commit, nil, nil, issuers{}, nil)
	probe := func() map[string]any {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if response.Code != http.StatusOK || health["ok"] != true || health["db"] != true {
			t.Fatalf("healthz = %d %#v, want 200 with ok and db true", response.Code, health)
		}
		return health
	}

	highest := highestMigrationFile(t)
	health := probe()
	if health["commit"] != commit {
		t.Fatalf("healthz commit = %#v, want %q", health["commit"], commit)
	}
	if health["schema_version"] != float64(highest) {
		t.Fatalf("healthz schema_version = %#v, want %d, the highest migration file", health["schema_version"], highest)
	}

	if _, err := database.Pool.Exec(context.Background(), "insert into schema_migrations (version) values ($1)", highest+1); err != nil {
		t.Fatalf("record a later migration: %v", err)
	}
	if got := probe()["schema_version"]; got != float64(highest+1) {
		t.Fatalf("healthz schema_version after the database recorded %d = %#v, want the database's", highest+1, got)
	}
}

// A binary the image build did not stamp says so: null, never an empty string or a guess. So does
// a process with no announcement of the fleet's build to report. Every field is always present,
// the ones nothing filled as null, outbox_publisher false - a process with NATS disabled publishes
// nothing - and idempotency_keys true, the binary's own fact.
func TestHealthzReportsAnUnstampedCommitAsNull(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	want := map[string]any{
		"ok": false, "db": false, "nats": nil, "missing_streams": nil, "files": nil, "signin": nil, "service_tokens": nil, "github": nil,
		"commit": nil, "fleet_commit": nil, "schema_version": nil, "outbox_publisher": false,
		"idempotency_keys": true,
	}
	for field, value := range want {
		if got, found := health[field]; !found || got != value {
			t.Fatalf("healthz %s = %#v (present %t), want %#v", field, got, found, value)
		}
	}
	if len(health) != len(want) {
		t.Fatalf("healthz = %#v, want exactly the fields %v", health, want)
	}
}

// /healthz names each GitHub read from the value main hands it alone (gitHubReads): off for a read
// this process does not run, whatever the record holds of it; unknown before the copy of the
// record has loaded; no_attempt for a read the record holds no attempt of; and succeeded or failed
// from the attempt it holds, with that attempt's time in UTC, and the cause of a failed one. `at`
// and `cause` are present and null wherever the state carries neither, and the keys come in
// githubreads.Reads' order. A row of a read this build does not make, the CI reconcile's
// `ci_reconcile` among them, is in no answer. A failed read leaves the status 200 and `ok` true,
// and a database that does not answer leaves the entries as the copy has them beside its 503.
func TestHealthzNamesEachStateOfAGitHubReadFromItsCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	succeededAt := time.Date(2026, 11, 18, 3, 4, 5, 678901000, time.FixedZone("UTC+2", 2*60*60))
	failedAt := succeededAt.Add(90 * time.Second)
	cause := "GET https://api.github.com/repos/acme/deploy/installation: status 503: unavailable"
	const unmade = "ci_reconcile"
	unmadeRow := githubreads.Recorded{Read: githubreads.Read(unmade), At: failedAt, Cause: "a read this build does not make"}
	recorded := loadedGitHubReadCopy(t, []githubreads.Recorded{
		{Read: githubreads.ArchitectureImport, At: succeededAt, Succeeded: true},
		{Read: githubreads.DeliveryReconcile, At: failedAt, Cause: cause},
		unmadeRow,
	})
	reads := &gitHubReads{recordCopy: recorded, runs: map[githubreads.Read]bool{
		githubreads.WebhookRedelivery:  true,
		githubreads.ArchitectureImport: true,
		githubreads.DeliveryReconcile:  true,
	}}
	// entry is an entry as written: at in RFC 3339 UTC, and at and cause null where nil.
	entry := func(state string, at *time.Time, failure *string) map[string]any {
		answer := map[string]any{"state": state, "at": nil, "cause": nil}
		if at != nil {
			answer["at"] = at.UTC().Format(time.RFC3339Nano)
		}
		if failure != nil {
			answer["cause"] = *failure
		}
		return answer
	}
	// requireNoUnmadeRead requires github to name no entry for the read this build does not make.
	requireNoUnmadeRead := func(when string, github json.RawMessage) {
		t.Helper()
		if keys := jsonObjectKeys(t, github); slices.Contains(keys, unmade) {
			t.Errorf("healthz %s: github keys %q name %s, a read this build does not make", when, keys, unmade)
		}
	}
	fromTheCopy := map[string]map[string]any{
		"webhook_redelivery":  entry("no_attempt", nil, nil),
		"architecture_import": entry("succeeded", &succeededAt, nil),
		"delivery_reconcile":  entry("failed", &failedAt, &cause),
	}

	status, health := probeGitHubReads(t, database, reads)
	if status != http.StatusOK || !health.OK || !health.DB {
		t.Fatalf("healthz with a failed GitHub read = %d, ok %t, db %t; want 200 with ok and db true", status, health.OK, health.DB)
	}
	requireGitHubReads(t, "with the copy loaded", health.GitHub, fromTheCopy)
	requireNoUnmadeRead("with the copy loaded", health.GitHub)

	status, health = probeGitHubReads(t, nil, reads)
	if status != http.StatusServiceUnavailable || health.OK || health.DB {
		t.Fatalf("healthz with no database = %d, ok %t, db %t; want 503 with ok and db false", status, health.OK, health.DB)
	}
	requireGitHubReads(t, "with no database", health.GitHub, fromTheCopy)
	requireNoUnmadeRead("with no database", health.GitHub)

	// A read the record holds no attempt of is no_attempt, though the record holds a row of a read
	// this build does not make.
	unattempted := &gitHubReads{recordCopy: loadedGitHubReadCopy(t, []githubreads.Recorded{unmadeRow}), runs: reads.runs}
	_, health = probeGitHubReads(t, database, unattempted)
	requireGitHubReads(t, "with no attempt recorded", health.GitHub, map[string]map[string]any{
		"webhook_redelivery":  entry("no_attempt", nil, nil),
		"architecture_import": entry("no_attempt", nil, nil),
		"delivery_reconcile":  entry("no_attempt", nil, nil),
	})
	requireNoUnmadeRead("with no attempt recorded", health.GitHub)

	// A read this process does not run is off, though the record holds a failed attempt of it.
	notRun := &gitHubReads{recordCopy: recorded, runs: map[githubreads.Read]bool{
		githubreads.WebhookRedelivery:  true,
		githubreads.ArchitectureImport: true,
	}}
	_, health = probeGitHubReads(t, database, notRun)
	requireGitHubReads(t, "with the delivery reconcile not run", health.GitHub, map[string]map[string]any{
		"webhook_redelivery":  entry("no_attempt", nil, nil),
		"architecture_import": entry("succeeded", &succeededAt, nil),
		"delivery_reconcile":  entry("off", nil, nil),
	})
	requireNoUnmadeRead("with the delivery reconcile not run", health.GitHub)

	unloaded := &gitHubReads{recordCopy: &githubreads.Copy{}, runs: notRun.runs}
	_, health = probeGitHubReads(t, database, unloaded)
	requireGitHubReads(t, "before the copy has loaded", health.GitHub, map[string]map[string]any{
		"webhook_redelivery":  entry("unknown", nil, nil),
		"architecture_import": entry("unknown", nil, nil),
		"delivery_reconcile":  entry("off", nil, nil),
	})
	requireNoUnmadeRead("before the copy has loaded", health.GitHub)
}

// loadedGitHubReadCopy is a copy of the record of GitHub reads whose first load read rows, as
// githubreads.Copy.Run leaves it at start. It runs until the test ends.
func loadedGitHubReadCopy(t *testing.T, rows []githubreads.Recorded) *githubreads.Copy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	recorded := &githubreads.Copy{}
	go recorded.Run(ctx, func(context.Context) ([]githubreads.Recorded, error) { return rows, nil }, nil, nil)
	testwait.Eventually(t, "the copy's first load", func() bool {
		_, loaded := recorded.Rows()
		return loaded
	})
	return recorded
}

// gitHubReadsHealth is the part of /healthz the GitHub read tests read: `github` as written.
type gitHubReadsHealth struct {
	OK     bool            `json:"ok"`
	DB     bool            `json:"db"`
	GitHub json.RawMessage `json:"github"`
}

// probeGitHubReads answers one /healthz from database and reads, returning its status and body.
func probeGitHubReads(t *testing.T, database *store.Store, reads *gitHubReads) (int, gitHubReadsHealth) {
	t.Helper()
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, reads).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health gitHubReadsHealth
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health response %s: %v", response.Body.String(), err)
	}
	return response.Code, health
}

// requireGitHubReads requires github to hold each read in githubreads.Reads' order, each
// entry exactly the want of its key: its state, and its at and cause, present when null.
func requireGitHubReads(t *testing.T, when string, github json.RawMessage, want map[string]map[string]any) {
	t.Helper()
	var order []string
	for _, read := range githubreads.Reads() {
		order = append(order, string(read))
	}
	if keys := jsonObjectKeys(t, github); !slices.Equal(keys, order) {
		t.Fatalf("healthz %s: github keys %q, want %q", when, keys, order)
	}
	var entries map[string]map[string]any
	if err := json.Unmarshal(github, &entries); err != nil {
		t.Fatalf("healthz %s: decode github %s: %v", when, github, err)
	}
	for read, wantEntry := range want {
		if !reflect.DeepEqual(entries[read], wantEntry) {
			t.Errorf("healthz %s: github %s = %#v, want %#v", when, read, entries[read], wantEntry)
		}
	}
}

// jsonObjectKeys is the keys of the JSON object raw, in the order it writes them.
func jsonObjectKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("%s is not a JSON object (%v, %v)", raw, token, err)
	}
	var keys []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", raw, err)
		}
		keys = append(keys, token.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("read the value of %v in %s: %v", token, raw, err)
		}
	}
	return keys
}

// /healthz says whether this process publishes the events outbox: true while its outbox holds the
// publisher hold, false while it stands by for the other process's, and false again once it has
// stopped and released the hold. It never decides ok.
func TestHealthzReportsWhetherThisProcessPublishesTheOutbox(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	type process struct {
		outbox  *outbox.Outbox
		handler http.Handler
		stop    func()
	}
	start := func(database *store.Store, stoodBy func()) *process {
		t.Helper()
		client, err := bus.Connect([]string{url})
		if err != nil {
			t.Fatalf("connect NATS: %v", err)
		}
		t.Cleanup(client.Close)
		pool, err := database.Pool.Outbox()
		if err != nil {
			t.Fatalf("open the outbox's pool: %v", err)
		}
		publisher := outbox.New(outbox.Deps{
			Store: &store.Store{Pool: pool}, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener,
			StoodBy: stoodBy,
		})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { publisher.Run(ctx); close(done) }()
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return &process{outbox: publisher, handler: dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: client, presence: newStreamPresence(streamUnknown)}, publisher, nil, "", nil, nil, issuers{}, nil), stop: stop}
	}
	probe := func(p *process) bool {
		t.Helper()
		response := httptest.NewRecorder()
		p.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if response.Code != http.StatusOK || health["ok"] != true {
			t.Fatalf("healthz = %d %#v, want 200 and ok whether or not this process publishes", response.Code, health)
		}
		publishing, isBool := health["outbox_publisher"].(bool)
		if !isBool {
			t.Fatalf("healthz outbox_publisher = %#v, want a boolean", health["outbox_publisher"])
		}
		return publishing
	}

	first := start(database, nil)
	testwait.Until(t, "healthz to report the only outbox publishing", func() (bool, bool) {
		publishing := probe(first)
		return publishing, publishing
	})

	stoodBy := make(chan struct{})
	second := start(storetest.SecondProcess(t, database), sync.OnceFunc(func() { close(stoodBy) }))
	testwait.Receive(t, "the second outbox to try the publisher hold and find it held", stoodBy)
	if probe(second) || !probe(first) {
		t.Fatalf("outbox_publisher: first %t, second %t, want only the first, which holds the publisher hold", probe(first), probe(second))
	}

	first.stop()
	if probe(first) {
		t.Fatal("healthz reported a stopped outbox publishing")
	}
	// TestOneProcessPublishesTheOutboxAtATime (multiprocess) checks the take-over bound.
	// Here only the publishing state after the hand-off decides the result.
	testwait.Until(t, "healthz to report the standby publishing once the holder stops", func() (bool, bool) {
		publishing := probe(second)
		return publishing, publishing
	})
}

// /healthz says this build judges a write's Idempotency-Key (INFRA-258), which the deploy check
// reads (scripts/e2e/lib/dispatch-keyed-comment.ts): an earlier Dispatch ignores the header and
// would run a retried write again. It is the binary's fact, so a probe that answers 503 - its
// database down, closed or never configured - carries it in its body as a 200 does, and the check
// reads the body whatever the status.
func TestHealthzReportsThatWritesTakeIdempotencyKeys(t *testing.T) {
	t.Parallel()
	closed := storetest.Open(t)
	testwait.Returns(t, "every connection of the closed database's pool to come back, so the pool closes", closed.Pool.Close)
	for name, probe := range map[string]struct {
		database *store.Store
		status   int
	}{
		"a database":        {storetest.Open(t), http.StatusOK},
		"a closed database": {closed, http.StatusServiceUnavailable},
		"no database":       {nil, http.StatusServiceUnavailable},
	} {
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), metrics.New(), probe.database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if response.Code != probe.status {
			t.Errorf("healthz with %s: status %d, want %d", name, response.Code, probe.status)
		}
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if health["idempotency_keys"] != true {
			t.Errorf("healthz with %s: idempotency_keys = %#v, want true", name, health["idempotency_keys"])
		}
	}
}

// highestMigrationFile is the number of the last up migration in the source tree, read the way
// store.Migrate names versions: the digits before the first underscore.
func highestMigrationFile(t *testing.T) int {
	t.Helper()
	names, err := filepath.Glob("../../internal/dispatch/store/migrations/*.up.sql")
	if err != nil || len(names) == 0 {
		t.Fatalf("list migrations: %v (%d files)", err, len(names))
	}
	highest := 0
	for _, name := range names {
		prefix, _, _ := strings.Cut(filepath.Base(name), "_")
		version, err := strconv.Atoi(prefix)
		if err != nil {
			t.Fatalf("migration %s: %v", name, err)
		}
		highest = max(highest, version)
	}
	return highest
}

// /healthz answers while every connection of the shared pool is held. A busy period
// legitimately empties that pool - writers queued on one issue's row lock hold theirs until
// they commit - and a probe that queues behind them is read as a dead process: the ALB fails
// it at five seconds, ECS replaces the task, and every in-flight request of every other client
// is cancelled. The probe therefore takes its connection from a pool of its own, and the short
// client timeout here is what tells a queued probe from an answered one. The shared pool here
// holds four connections: the property holds at any size, and holding all of production's
// sixty-four while the other packages' tests share the server would push a default Postgres
// past its hundred.
func TestHealthzAnswersWhileEveryPooledConnectionIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().Copy()
	config.MaxConns = 4
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a four-connection shared pool: %v", err)
	}
	database := &store.Store{Pool: store.NewPool(shared)}
	t.Cleanup(database.Pool.Close)
	for held := int32(0); held < database.Pool.Config().MaxConns; held++ {
		connection, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("hold pooled connection %d: %v", held, err)
		}
		defer connection.Release()
	}

	server := httptest.NewServer(dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil))
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	started := time.Now()
	response, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("health probe with every pooled connection held: %v (after %s)", err, time.Since(started))
	}
	defer response.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.StatusCode != http.StatusOK || health["ok"] != true || health["db"] != true {
		t.Fatalf("health probe = %d %#v, want 200 with ok and db true", response.StatusCode, health)
	}
}

// /healthz answers inside the load balancer's timeout when Postgres stops answering at all:
// packets dropped, nothing refused and nothing reset, which is what a security-group change, an
// availability-zone partition, or an endpoint that accepts and then stalls looks like to the
// client. A stopped container cannot produce it - its port refuses instantly - so the probe's
// own wait only shows here. Without store.HealthProbeTimeout that wait is two minutes on a
// cold dial, which pgxpool floors it at, and unbounded once the connection is up, because an
// http.Server request context carries no deadline: either way the probe does not answer, and
// three polls that never answer replace the task and cancel every in-flight request of every
// other client - the outcome the health pool exists to prevent. 503 is the right answer here;
// silence is not.
//
// The health pool opens on the first probe, so black-holing the link before that probe leaves
// nothing to race: the connection this test hangs on is dialled after the outage begins. That
// makes this the cold case; the warm one, which production actually runs, is the unbounded one,
// and TestAHealthProbeOverAnOpenConnectionToAFrozenDatabaseEndsAtTheStoresBound measures it: a
// probe over a health connection already open, to a database that then stops answering.
func TestHealthzAnswersWhilePostgresStopsAnswering(t *testing.T) {
	// Not parallel: it holds a step to a wall-clock bound load could break (the client's 5 s timeout
	// around a 2 s unanswered probe).
	migrated := storetest.Open(t)
	dsn, err := url.Parse(migrated.Pool.Config().ConnString())
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	var blackholed atomic.Bool
	dsn.Host = blackholePostgres(t, dsn.Host, &blackholed)

	database, err := store.Open(context.Background(), dsn.String())
	if err != nil {
		t.Fatalf("open the store through the proxy: %v", err)
	}
	t.Cleanup(func() {
		blackholed.Store(false)
		database.Pool.Close()
	})

	// The zero clock.Deadline keeps the probe's bound at store.HealthProbeTimeout on the real clock,
	// as main arms it: that bound is what this row tests.
	server := httptest.NewServer(dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil))
	defer server.Close()
	// The shared pool's own round trip is the control: the link works right up to the outage.
	if _, err := database.Pool.Exec(context.Background(), "select 1"); err != nil {
		t.Fatalf("query through the proxy before the outage: %v", err)
	}

	// The load balancer's own timeout: a poll it has not heard back from in five seconds is a
	// failure, and three consecutive failures replace the task.
	client := &http.Client{Timeout: 5 * time.Second}

	blackholed.Store(true)
	started := time.Now()
	response, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("health probe with Postgres unreachable: %v (after %s)", err, time.Since(started))
	}
	defer response.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || health["db"] != false || health["schema_version"] != nil {
		t.Fatalf("health probe with Postgres unreachable = %d %#v, want 503 with db false and no schema version",
			response.StatusCode, health)
	}
}

// unansweringBucket is a file store whose bucket never answers its probe: Healthy waits out the
// two seconds files.S3 bounds its HeadBucket by, as a hung HeadBucket does.
type unansweringBucket struct{ *filestest.Memory }

func (unansweringBucket) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	<-ctx.Done()
	return ctx.Err()
}

// /healthz still answers inside the tightest prober's three seconds when Postgres and the
// file store's bucket both stop answering. Each probe is bounded at two seconds on its own, so
// run one after the other they took four, and the compose healthcheck and the deploy script
// read that silence as a dead process; run side by side they take two.
func TestHealthzAnswersWhilePostgresAndTheBucketBothStopAnswering(t *testing.T) {
	// Not parallel: it holds a step to a wall-clock bound load could break (the client's 3 s timeout
	// around a 2 s probe and a 2 s bucket).
	migrated := storetest.Open(t)
	dsn, err := url.Parse(migrated.Pool.Config().ConnString())
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	var blackholed atomic.Bool
	dsn.Host = blackholePostgres(t, dsn.Host, &blackholed)
	database, err := store.Open(context.Background(), dsn.String())
	if err != nil {
		t.Fatalf("open the store through the proxy: %v", err)
	}
	t.Cleanup(func() {
		blackholed.Store(false)
		database.Pool.Close()
	})
	bucket := unansweringBucket{filestest.NewMemory()}
	// The zero clock.Deadline keeps the probe's bound at store.HealthProbeTimeout on the real clock,
	// as main arms it: that bound is what this row tests.
	server := httptest.NewServer(dispatchHandler(http.NewServeMux(), metrics.New(), database, clock.Deadline{}, natsHealth{}, nil, bucket, "", nil, nil, issuers{}, nil))
	defer server.Close()

	client := &http.Client{Timeout: 3 * time.Second}
	blackholed.Store(true)
	started := time.Now()
	response, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("health probe with Postgres and the bucket unreachable: %v (after %s)", err, time.Since(started))
	}
	defer response.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || health["db"] != false || health["files"] != false {
		t.Fatalf("health probe with Postgres and the bucket unreachable = %d %#v, want 503 with db and files false",
			response.StatusCode, health)
	}
}

// blackholePostgres puts a proxy in front of upstream and returns its address. While blackholed
// is set, bytes stop moving in both directions and nothing is refused, reset or closed, so a
// client waiting on a reply waits for as long as its own deadline allows.
func blackholePostgres(t *testing.T, upstream string, blackholed *atomic.Bool) string {
	t.Helper()
	return listenPostgresProxy(t, func(client net.Conn) {
		proxyPostgresConnection(client, upstream, blackholed)
	})
}

// listenPostgresProxy listens on a loopback TCP port and returns its address. It serves each
// accepted connection in its own goroutine and closes the listener when the test ends.
func listenPostgresProxy(t *testing.T, serve func(client net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the Postgres proxy: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(client)
		}
	}()
	return listener.Addr().String()
}

// slowPostgresDials counts the upstream dials the proxy makes with and without a delay, and the
// SSLRequests it rejects because they hide the startup message that names the connection's pool.
type slowPostgresDials struct {
	delayed     atomic.Int64
	undelayed   atomic.Int64
	sslRequests atomic.Int64
}

// slowPostgres puts a proxy in front of upstream and returns its address and dial counts. It
// reads each connection's first message (slowPostgresFirstMessage) and rejects SSLRequest.
// With delayEveryDial it delays every startup and CancelRequest it forwards by dialDelay.
// Otherwise it delays only startups naming dispatch-health and forwards the rest at once. Nothing
// is ever black-holed. The proxy is how a test makes a process pay for a cold dial what a loaded
// database charges for one.
func slowPostgres(t *testing.T, upstream string, dialDelay time.Duration, delayEveryDial bool) (string, *slowPostgresDials) {
	t.Helper()
	dials := new(slowPostgresDials)
	address := listenPostgresProxy(t, func(client net.Conn) {
		slowPostgresConnection(client, upstream, dialDelay, delayEveryDial, dials)
	})
	return address, dials
}

// maxPostgresFirstMessage is the longest first message the proxy reads: Postgres refuses a startup
// packet over 10,000 bytes past its four-byte length field.
const maxPostgresFirstMessage = 4 + 10_000

// slowPostgresConnection reads the client's first message whole, with no deadline of its own,
// and acts on slowPostgresFirstMessage's answer. It holds a delayed dial with testwait.Pause
// before dialing upstream, so the proxy answers late on purpose. It records an SSLRequest and
// closes that connection. When it forwards a connection, it sends the bytes it read upstream
// and pumps both ways.
func slowPostgresConnection(client net.Conn, upstream string, dialDelay time.Duration, delayEveryDial bool, dials *slowPostgresDials) {
	defer client.Close()
	var length [4]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 8 || size > maxPostgresFirstMessage {
		return
	}
	first := make([]byte, size)
	copy(first, length[:])
	if _, err := io.ReadFull(client, first[4:]); err != nil {
		return
	}
	switch action := slowPostgresFirstMessage(first); action {
	case postgresForward, postgresDelay:
		if delayEveryDial || action == postgresDelay {
			testwait.Pause(dialDelay)
			dials.delayed.Add(1)
		} else {
			dials.undelayed.Add(1)
		}
	case postgresRejectSSL:
		dials.sslRequests.Add(1)
		return
	default:
		return
	}
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer server.Close()
	if _, err := server.Write(first); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	_, _ = io.Copy(server, client)
}

// postgresFirstAction is what slowPostgres does with a connection, by its first message.
type postgresFirstAction string

const (
	postgresForward   postgresFirstAction = "forward"
	postgresDelay     postgresFirstAction = "delay"
	postgresRejectSSL postgresFirstAction = "reject SSLRequest"
	postgresInvalid   postgresFirstAction = "invalid first message"
)

// slowPostgresFirstMessage uses pgproto3 to decode a complete first message and selects the
// proxy's action.
func slowPostgresFirstMessage(message []byte) postgresFirstAction {
	if len(message) < 8 || len(message) > maxPostgresFirstMessage ||
		binary.BigEndian.Uint32(message[:4]) != uint32(len(message)) {
		return postgresInvalid
	}
	startup, err := pgproto3.NewBackend(bytes.NewReader(message), nil).ReceiveStartupMessage()
	if err != nil {
		return postgresInvalid
	}
	switch startup := startup.(type) {
	case *pgproto3.StartupMessage:
		if startup.Parameters["application_name"] == "dispatch-health" {
			return postgresDelay
		}
		return postgresForward
	case *pgproto3.SSLRequest:
		return postgresRejectSSL
	case *pgproto3.CancelRequest:
		return postgresForward
	default:
		return postgresInvalid
	}
}

// proxyPostgresConnection completes the client's handshake even while the link is black-holed,
// before it dials upstream, which is what a dropped SYN-ACK path leaves a client holding: a
// connected socket nobody is answering on. The kernel completes that handshake on the listening
// socket, so the wait is not a connection the client sees refused; it is the answer taking its time.
func proxyPostgresConnection(client net.Conn, upstream string, blackholed *atomic.Bool) {
	defer client.Close()
	for blackholed.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer server.Close()
	done := make(chan struct{}, 2)
	go pumpUntilBlackholed(server, client, blackholed, done)
	go pumpUntilBlackholed(client, server, blackholed, done)
	<-done
}

// pumpUntilBlackholed copies src to dst, freezing while the link is black-holed rather than
// tearing the connection down: a dropped packet does not close a socket.
func pumpUntilBlackholed(dst, src net.Conn, blackholed *atomic.Bool, done chan<- struct{}) {
	defer func() { done <- struct{}{} }()
	buffer := make([]byte, 32*1024)
	for {
		if blackholed.Load() {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err := src.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
			return
		}
		read, err := src.Read(buffer)
		if read > 0 {
			if _, err := dst.Write(buffer[:read]); err != nil {
				return
			}
		}
		if err != nil {
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				continue
			}
			return
		}
	}
}

// envGetter is what the settings table reads from an environment holding exactly values: a key
// present is set, even when its value is empty.
func envGetter(values map[string]string) settingValues {
	return readSettings(func(key string) (string, bool) {
		value, set := values[key]
		return value, set
	})
}

// memoryTestServeEnv makes this test binary run main, so the memory tests (memory_test.go, built
// under the `memory` tag) drive a real Dispatch process and read its own resident memory.
const memoryTestServeEnv = "DISPATCH_MEMORY_TEST_SERVE"

// dispatchTestParallelism is how many of this package's parallel tests run at once when the
// command line names no -parallel (TestMain). Most of them wait - on a Dispatch process they
// started, on Postgres, on a product timer - rather than compute: serially the test binary and its
// processes kept about a tenth of a core busy (41 CPU-s over 376 s, 4 CPUs, build pod). go test's
// default, GOMAXPROCS, is four on CI's runner; eight lets the tests that start no process run
// beside the ones that hold the four process slots (dispatchSlots).
//
// The memory build sets it to zero, which keeps go test's default (parallelism_memory_test.go):
// its tests measure processes' memory against a runner's 16 GB and were sized at that default.
var dispatchTestParallelism = 8

var twoBuildCLIDir string

// TestMain runs the package's tests, or, run by a memory test with memoryTestServeEnv set, is that
// test's Dispatch server. It sets the package's default -parallel (dispatchTestParallelism) before
// parsing the command line, so an explicit -parallel still wins. It starts selected builds, and,
// before running the tests, makes Open's template and the package's two filled templates, the boot
// test's (issueSessionsBootTemplate) and restoreTemplate
// (TestKeywordVersionsRestoreWritesEachWholeVectorBack), under storetest.MainEager, so no test pays
// for them: made by that test's OpenFilled, restoreTemplate's write and fill of the short specs
// would be in the test's own time. So making it here moves them out of that test, and saves no
// work. Every run of the binary that runs the tests pays for it, 0.45 to 0.7 s in the pod, where
// the write and the fill took about 0.35 s in the test's first leaf: the rest is the template's
// copy of Open's and storetest's checks of it. That is paid by a run of other tests by name too,
// such as the run of the rows whose bound is on time alone in CI's step "Test the rows whose bound
// is on time, alone" (.github/workflows/ci-job-envoy-go.yaml). A copy run as the server makes
// neither template: it runs main and exits before MainEager. Only TestMain makes a server of a copy
// a test starts: without it, such a copy runs the tests, each of which starts copies that run them
// again. dispatchCopy refuses to start a copy in such a process (dispatchCopyRefusal), and
// TestACopyStartedAsTheServerRunsMain fails in such a build by name.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	if os.Getenv(memoryTestServeEnv) == "1" {
		main()
		os.Exit(0)
	}
	if dispatchTestParallelism > 0 {
		if err := flag.Set("test.parallel", strconv.Itoa(dispatchTestParallelism)); err != nil {
			panic("set this package's default -parallel: " + err.Error())
		}
	}
	flag.Parse()
	os.Exit(cmdtest.Run(func() int {
		wait := startDispatchEarlyBuilds()
		code := storetest.MainEager(m, issueSessionsBootTemplate, restoreTemplate)
		wait()
		if dir := newerBuildOverlay.dir; dir != "" {
			if err := os.RemoveAll(dir); err != nil {
				fmt.Fprintf(os.Stderr, "remove the newer build's overlay: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
		}
		if twoBuildCLIDir != "" {
			if err := os.RemoveAll(twoBuildCLIDir); err != nil {
				fmt.Fprintf(os.Stderr, "remove the current CLI bundle: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
		}
		return code
	}))
}

// dispatchCopy is the path of this test binary, which a memory test runs as its Dispatch server
// with memoryTestServeEnv=1 in the copy's environment. It fails t where dispatchCopyRefusal
// refuses.
func dispatchCopy(t *testing.T) string {
	t.Helper()
	if err := dispatchCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

// dispatchCopyRefusal is why this process may start no copy of this test binary, nil when it may.
// A process that has memoryTestServeEnv=1 was started as a Dispatch server, and TestMain runs such
// a process as the server, so one that runs the tests runs in a build without TestMain, and a copy
// started there would run the tests again.
func dispatchCopyRefusal() error {
	if os.Getenv(memoryTestServeEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as a Dispatch server, but it runs the tests: this build of the tests has no TestMain that runs the server, and a copy started here would run the tests again", memoryTestServeEnv)
	}
	return nil
}

// dispatchCopyRefusal, which dispatchCopy asks before any copy starts, refuses a process that has
// memoryTestServeEnv=1 and no other. While TestMain is in the build no copy reaches it, so this test
// is what holds the refusal.
func TestAProcessStartedAsTheServerStartsNoCopy(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process.
	fixtureenv.Unset(t, memoryTestServeEnv)
	if err := dispatchCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", memoryTestServeEnv, err)
	}
	t.Setenv(memoryTestServeEnv, "1")
	if err := dispatchCopyRefusal(); err == nil || !strings.Contains(err.Error(), memoryTestServeEnv+"=1") {
		t.Fatalf("with %s=1: %v, want a refusal that names it", memoryTestServeEnv, err)
	}
}

// A copy started with memoryTestServeEnv=1 runs main: given -h, main reads it as a subcommand it
// does not know and refuses it, exit 2. In a build without TestMain, the testing package reads -h
// before any test runs, prints its own flag usage and exits 0, so this test fails there by name and
// its copy starts no copy of its own.
func TestACopyStartedAsTheServerRunsMain(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(dispatchCopy(t), "-h")
	cmd.Env = append(os.Environ(), memoryTestServeEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if want := `envoy-dispatch: unknown subcommand "-h"`; !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.HasPrefix(string(out), want) {
		t.Fatalf("a copy started as the Dispatch server with -h: %v, want exit 2 and a refusal that starts %q\n%s", err, want, out)
	}
}

func TestWriteBlockIDBackfillReportLabelsSkippedDocuments(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	writeBlockIDBackfillReport(&output, docs.BlockIDBackfill{
		ArtifactID: "artifact-1",
		Skipped:    "service stopping",
	})
	const want = "artifact-1 skipped (service stopping)\n"
	if got := output.String(); got != want {
		t.Fatalf("backfill skipped output = %q, want %q", got, want)
	}
}

func TestWriteBlockIDBackfillReportLabelsDocumentErrors(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if writeBlockIDBackfillReport(&output, docs.BlockIDBackfill{
		ArtifactID: "artifact-1",
		Err:        errors.New("persist update"),
	}) {
		t.Fatal("error report succeeded")
	}
	const want = "artifact-1 error (persist update)\n"
	if got := output.String(); got != want {
		t.Fatalf("backfill error output = %q, want %q", got, want)
	}
}

func TestWriteAnchorBlockBackfillReport(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	writeAnchorBlockBackfillReport(&output, docs.AnchorBlockBackfill{Asks: 2, Comments: 3, Skipped: 1})
	const want = "backfill-anchor-blocks: asks=2 comments=3 skipped=1\n"
	if got := output.String(); got != want {
		t.Fatalf("anchor block backfill output = %q, want %q", got, want)
	}
}

// An empty dashboard origin would make every URL-form mention unrecognisable and the rebuild
// would delete them all, so the subcommand refuses before it opens the database.
func TestRebuildRefsRefusesWithoutServerURL(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if code := rebuildRefs(context.Background(), "postgres://unused", "  ", text.Origins{}, &output); code != 1 {
		t.Fatalf("rebuild-refs without server URL exited %d, want 1", code)
	}
	got := output.String()
	if !strings.Contains(got, "DISPATCH_SERVER_URL") || !strings.Contains(got, "dispatch.serverUrl") || strings.Contains(got, "dispatch.server_url") {
		t.Fatalf("rebuild-refs refusal = %q, want DISPATCH_SERVER_URL and dispatch.serverUrl, not dispatch.server_url", got)
	}
	output.Reset()
	if code := rebuildRefs(context.Background(), "", "https://dispatch.example", text.NewOrigins("https://dispatch.example"), &output); code != 1 || !strings.Contains(output.String(), "DATABASE_URL is required") {
		t.Fatalf("rebuild-refs without DATABASE_URL: code=%d output=%q", code, output.String())
	}
}

// An argument envoy-dispatch does not know is refused, never served: the server migrates the
// database at boot, so a subcommand an image does not know would otherwise apply its migrations.
// backfill-embeddings is one such argument now: the server's embedding queue keeps coverage
// itself.
func TestRunSubcommandRefusesAnUnknownSubcommand(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cenus", "backfill-embeddings"} {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(context.Background(), []string{name}, envGetter(nil), &stdout, &stderr)
		if code != 2 {
			t.Fatalf("%s: exit %d, want 2", name, code)
		}
		for _, want := range []string{fmt.Sprintf("unknown subcommand %q", name), "census", "redeliver-webhooks"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("%s: stderr %q lacks %q", name, stderr.String(), want)
			}
		}
		if strings.Contains(stderr.String(), "DATABASE_URL") || strings.Contains(stderr.String(), "backfill-embeddings,") {
			t.Errorf("%s: stderr %q reads like a boot, or still lists backfill-embeddings", name, stderr.String())
		}
	}
}

// `envoy-dispatch versions` exits 2 when it cannot be taken, 0 over a database this image
// migrated, and 1 when a recorded version names another file, which it prints. The control is the
// migrated database itself, read before the row is changed.
func TestVersionsSubcommandExitCodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var out, errOut bytes.Buffer
	if code := versions(ctx, "", &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "DATABASE_URL is required") {
		t.Errorf("no URL: exit %d, stderr %q", code, errOut.String())
	}
	database := storetest.Open(t)
	url := database.Pool.Config().ConnString()
	out.Reset()
	errOut.Reset()
	if code := versions(ctx, url, &out, &errOut); code != 0 || !strings.HasSuffix(strings.TrimSpace(out.String()), "versions: ok") {
		t.Fatalf("control, a migrated database: exit %d, stderr %q, stdout:\n%s", code, errOut.String(), out.String())
	}
	if _, err := database.Pool.Exec(ctx, "update schema_migrations set name = '0001_another_branch.up.sql' where version = 1"); err != nil {
		t.Fatalf("record another file under version 1: %v", err)
	}
	out.Reset()
	if code := versions(ctx, url, &out, &errOut); code != 1 || !strings.Contains(out.String(), "versions: REFUSED version 1 is recorded as 0001_another_branch.up.sql") {
		t.Errorf("another file under version 1: exit %d, stdout:\n%s", code, out.String())
	}
}

func TestWriteRebuildRefsReport(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	writeRebuildRefsReport(&output, refs.Rebuild{Documents: 4, Asks: 3, Comments: 2, Messages: 1, Orphans: 5, Edges: 9, BlocksOwed: 4, ItemsOwed: 6})
	const want = "rebuild-refs: documents=4 asks=3 comments=2 messages=1 orphans=5 edges=9 blocks_owed=4 items_owed=6\n"
	if got := output.String(); got != want {
		t.Fatalf("rebuild-refs output = %q, want %q", got, want)
	}
}

// devSignInEnvironment is a boot environment the dev sign-in fence accepts, with overrides
// applied; an override of "" leaves that variable empty, which resolveBootConfig reads as unset.
// With the flag overridden off it is a production cookie server, so it carries the sign-in.
func devSignInEnvironment(overrides map[string]string) settingValues {
	values := map[string]string{
		"DATABASE_URL":         "postgres://postgres:x@127.0.0.1:5432/dispatch_e2e?sslmode=disable",
		"DISPATCH_AGENT_TOKEN": "x",
		"DISPATCH_LISTEN_HOST": "127.0.0.1",
		"DISPATCH_DEV_SIGNIN":  "1",
	}
	for key, value := range overrides {
		values[key] = value
	}
	if values["DISPATCH_DEV_SIGNIN"] == "" && values["DISPATCH_SIGNIN_ISSUER"] == "" {
		values["DISPATCH_SIGNIN_ISSUER"] = "https://issuer.example/pool"
		values["DISPATCH_SIGNIN_CLIENT_ID"] = "dispatch-client"
		values["DISPATCH_SIGNIN_CLIENT_SECRET"] = "client-secret"
		values["DISPATCH_SIGNIN_GROUP"] = "dispatch-members"
	}
	return envGetter(values)
}

func TestResolveBootConfigDevSignInFlagValue(t *testing.T) {
	t.Parallel()
	// Off (getenv answers "" for an unset variable as for an empty one), the fence asks nothing of
	// the rest of the environment.
	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_DEV_SIGNIN":  "",
		"DISPATCH_LISTEN_HOST": "0.0.0.0",
		"DATABASE_URL":         "postgres://u@db.example.com/d",
		"DISPATCH_SIGNING_KEY": "abc",
	}))
	if err != nil || boot.DevSignIn {
		t.Fatalf("DISPATCH_DEV_SIGNIN unset: DevSignIn=%t err=%v, want off", boot.DevSignIn, err)
	}

	boot, err = resolveBootConfig(devSignInEnvironment(nil))
	if err != nil || !boot.DevSignIn {
		t.Fatalf("DISPATCH_DEV_SIGNIN=1: DevSignIn=%t err=%v, want on", boot.DevSignIn, err)
	}

	for _, flag := range []string{"true", "yes", "0", " 1"} {
		_, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": flag}))
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_DEV_SIGNIN") || !strings.Contains(err.Error(), strconv.Quote(flag)) {
			t.Errorf("DISPATCH_DEV_SIGNIN=%q: err = %v, want a refusal naming the variable and the value", flag, err)
		}
	}
}

func TestResolveBootConfigDevSignInRequiresCookieIdentity(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_IDENTITY") {
		t.Fatalf("header identity: err = %v, want a refusal naming DISPATCH_IDENTITY", err)
	}
}

// Header identity reads identity.UserHeader alone, so no setting can make it read a credential
// header as a person: any other name is refused, naming the one it reads, and every spelling of
// that one is accepted.
func TestResolveBootConfigHeaderIdentityReadsItsOwnHeaderAlone(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization", "X-Forwarded-User"} {
		_, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY": "header:" + name})))
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "header:X-Dispatch-User") {
			t.Errorf("DISPATCH_IDENTITY=header:%s: err = %v, want a refusal naming it and header:X-Dispatch-User", name, err)
		}
	}
	for _, name := range []string{"X-Dispatch-User", "x-dispatch-user", " X-DISPATCH-USER "} {
		if _, err := resolveBootConfig(envGetter(headerIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY": "header:" + name}))); err != nil {
			t.Errorf("DISPATCH_IDENTITY=header:%s: %v, want accepted", name, err)
		}
	}
}

// The fence checks the address the server binds, not a second reading of the variable: every
// spelling it accepts yields boot.ListenAddr, listenAddress's one value, which main binds.
func TestResolveBootConfigDevSignInChecksTheAddressItBinds(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"", "0.0.0.0", "::", "10.0.0.5", "localhost", "::ffff:127.0.0.1", "[::1%lo]", "]]::1[[", "[[::1]]", "127.0.0.1:9000", "[::1]:9000"} {
		boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_LISTEN_HOST": host}))
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_LISTEN_HOST") {
			t.Errorf("DISPATCH_LISTEN_HOST=%q: listen address %q, err = %v; want a refusal naming DISPATCH_LISTEN_HOST", host, boot.ListenAddr, err)
		}
	}
	for host, want := range map[string]string{
		"127.0.0.1":       "127.0.0.1:8799",
		" 127.0.0.1 ":     "127.0.0.1:8799",
		"[127.0.0.1]":     "127.0.0.1:8799",
		"127.255.255.254": "127.255.255.254:8799",
		"::1":             "[::1]:8799",
		"[::1]":           "[::1]:8799",
		"0:0:0:0:0:0:0:1": "[0:0:0:0:0:0:0:1]:8799",
	} {
		environment := devSignInEnvironment(map[string]string{"DISPATCH_LISTEN_HOST": host, "DISPATCH_PORT": "8799"})
		bound, err := listenAddress(environment)
		if err != nil || bound != want {
			t.Fatalf("DISPATCH_LISTEN_HOST=%q: listenAddress = %q, %v; want %q", host, bound, err, want)
		}
		boot, err := resolveBootConfig(environment)
		if err != nil || boot.ListenAddr != bound {
			t.Errorf("DISPATCH_LISTEN_HOST=%q: ListenAddr = %q, %v; want the bound %q accepted", host, boot.ListenAddr, err, bound)
		}
	}

	// Without the flag the same field carries the address, so main binds one value either way, and
	// a bad port is refused before anything connects.
	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": "", "DISPATCH_LISTEN_HOST": "", "DISPATCH_PORT": "8799"}))
	if err != nil || boot.ListenAddr != ":8799" {
		t.Errorf("without the flag: ListenAddr = %q, %v; want \":8799\"", boot.ListenAddr, err)
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": "", "DISPATCH_PORT": "70000"})); err == nil || !strings.Contains(err.Error(), "DISPATCH_PORT") {
		t.Errorf("DISPATCH_PORT=70000: err = %v, want a refusal naming DISPATCH_PORT", err)
	}
}

// With DISPATCH_LISTEN_FD the fence checks the inherited socket's own address, which is what
// serves: a socket on every interface is refused, naming the variable, though DISPATCH_LISTEN_HOST
// names that socket's address correctly, and a loopback one is accepted.
func TestResolveBootConfigDevSignInChecksTheListenSocket(t *testing.T) {
	t.Parallel()
	wildcard, address := listeningFD(t, "tcp4", "0.0.0.0:0")
	_, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_LISTEN_FD": wildcard, "DISPATCH_LISTEN_HOST": "0.0.0.0"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_DEV_SIGNIN=1 is for a loopback server only") ||
		!strings.Contains(err.Error(), "DISPATCH_LISTEN_FD="+wildcard) || !strings.Contains(err.Error(), address.String()) {
		t.Errorf("dev sign-in on a socket on %s: err = %v, want the fence's refusal naming DISPATCH_LISTEN_FD and the address", address, err)
	}
	loopback, address := listeningFD(t, "tcp4", "127.0.0.1:0")
	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_LISTEN_FD": loopback}))
	if err != nil || !boot.DevSignIn || boot.ListenAddr != address.String() {
		t.Errorf("dev sign-in on a socket on %s: ListenAddr = %q, DevSignIn %t, %v; want accepted", address, boot.ListenAddr, boot.DevSignIn, err)
	}
}

// listeningFD listens on address and returns the number of a descriptor of the listening socket's
// own, as DISPATCH_LISTEN_FD names an inherited one, with the socket's address. Both close when the
// test ends; resolveBootConfig only inspects the descriptor.
func listeningFD(t *testing.T, network, address string) (string, *net.TCPAddr) {
	t.Helper()
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatalf("listen on %s: %v", address, err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	file, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return strconv.Itoa(int(file.Fd())), listener.Addr().(*net.TCPAddr)
}

func TestResolveBootConfigDevSignInRequiresALoopbackDatabase(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process.
	for _, tc := range []struct{ databaseURL, host string }{
		{databaseURL: "postgres://postgres:x@db.example.com:5432/d", host: "db.example.com"},
		{databaseURL: "postgres://u@10.0.0.5/d", host: "10.0.0.5"},
		{databaseURL: "postgres://u@127.0.0.1:5432,db.example.com:5432/d", host: "db.example.com"},
		{databaseURL: "host=db.example.com dbname=d", host: "db.example.com"},
		// pgx dials the host parameter, not the URL's authority.
		{databaseURL: "postgres://u@127.0.0.1:5432/d?host=db.example.com", host: "db.example.com"},
	} {
		_, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DATABASE_URL": tc.databaseURL}))
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), tc.host) {
			t.Errorf("DATABASE_URL=%q: err = %v, want a refusal naming DATABASE_URL and %s", tc.databaseURL, err, tc.host)
		}
	}
	for _, databaseURL := range []string{
		"postgres://u@127.0.0.1:5432/d",
		"postgres://u@localhost:5432/d",
		"postgres://u@[::1]:5432/d",
		"postgres:///d?host=/var/run/postgresql",
		"host=/tmp dbname=d",
	} {
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DATABASE_URL": databaseURL})); err != nil {
			t.Errorf("DATABASE_URL=%q: %v, want a loopback database accepted", databaseURL, err)
		}
	}

	// A URL naming no host is dialled at libpq's PGHOST default, which the check reads too.
	t.Setenv("PGHOST", "db.example.com")
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DATABASE_URL": "postgres:///d"})); err == nil || !strings.Contains(err.Error(), "db.example.com") {
		t.Errorf("DATABASE_URL=postgres:///d with PGHOST=db.example.com: err = %v, want a refusal naming db.example.com", err)
	}
}

func TestResolveBootConfigDevSignInRefusesAConfiguredSigningKey(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_SIGNING_KEY": "abc"}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNING_KEY") {
		t.Fatalf("configured signing key: err = %v, want a refusal naming DISPATCH_SIGNING_KEY", err)
	}
}

// With the flag a loopback client acts as any person it names, so the process may not publish
// into another machine's NATS.
func TestResolveBootConfigDevSignInRefusesRemoteNATS(t *testing.T) {
	t.Parallel()
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"})); err == nil || !strings.Contains(err.Error(), "ENVOY_ALLOW_REMOTE_NATS") {
		t.Fatalf("ENVOY_ALLOW_REMOTE_NATS=1 with NATS on: err = %v, want a refusal naming ENVOY_ALLOW_REMOTE_NATS", err)
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "DISPATCH_NATS_DISABLED": "1"})); err != nil {
		t.Fatalf("ENVOY_ALLOW_REMOTE_NATS=1 with NATS off: %v, want accepted", err)
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "DISPATCH_DEV_SIGNIN": ""})); err != nil {
		t.Fatalf("ENVOY_ALLOW_REMOTE_NATS=1 without the flag: %v, want accepted", err)
	}
}

// With the flag a loopback client acts as any person it names, so the process may not decide
// another machine's secrets broker requests as one.
func TestResolveBootConfigDevSignInRefusesARemoteAgentSecretsBroker(t *testing.T) {
	t.Parallel()
	broker := func(brokerURL string) map[string]string {
		return map[string]string{
			"DISPATCH_AGENT_SECRETS_URL":                brokerURL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
		}
	}
	for _, brokerURL := range []string{"https://broker.example.com", "http://10.0.0.5:13380"} {
		if _, err := resolveBootConfig(devSignInEnvironment(broker(brokerURL))); err == nil || !strings.Contains(err.Error(), "DISPATCH_AGENT_SECRETS_URL") {
			t.Errorf("DISPATCH_AGENT_SECRETS_URL=%s: err = %v, want a refusal naming DISPATCH_AGENT_SECRETS_URL", brokerURL, err)
		}
	}
	for _, brokerURL := range []string{"http://127.0.0.1:13380", "http://localhost:13380", "http://[::1]:13380"} {
		if _, err := resolveBootConfig(devSignInEnvironment(broker(brokerURL))); err != nil {
			t.Errorf("DISPATCH_AGENT_SECRETS_URL=%s: %v, want a loopback broker accepted", brokerURL, err)
		}
	}
	withoutFlag := broker("https://broker.example.com")
	withoutFlag["DISPATCH_DEV_SIGNIN"] = ""
	if _, err := resolveBootConfig(devSignInEnvironment(withoutFlag)); err != nil {
		t.Errorf("a remote broker without the flag: %v, want accepted", err)
	}
}

// With the flag a loopback client acts as any person it names, so the process may not deliver
// that human's mentions through another machine's Envoy listener.
func TestResolveBootConfigDevSignInRefusesARemoteEnvoyListener(t *testing.T) {
	t.Parallel()
	for _, listenerURL := range []string{"https://listener.example.com", "http://10.0.0.5:9020"} {
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": listenerURL})); err == nil || !strings.Contains(err.Error(), "ENVOY_URL") {
			t.Errorf("ENVOY_URL=%s: err = %v, want a refusal naming ENVOY_URL", listenerURL, err)
		}
	}
	// Unset, ENVOY_URL defaults to this machine's listener.
	for _, listenerURL := range []string{"", "http://127.0.0.1:9020", "http://localhost:9020", "http://[::1]:9020"} {
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": listenerURL})); err != nil {
			t.Errorf("ENVOY_URL=%q: %v, want a loopback listener accepted", listenerURL, err)
		}
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": "https://listener.example.com", "DISPATCH_DEV_SIGNIN": ""})); err != nil {
		t.Errorf("a remote listener without the flag: %v, want accepted", err)
	}
}

// devSignInOrigin is a dashboard origin the dev sign-in fence accepts.
const devSignInOrigin = "http://127.0.0.1:8799"

// With the flag a loopback client acts as any person it names, and a person can have the App probe
// and import any repository it is installed on, so an App private key from the environment may
// sign calls only to a loopback host. The refusal quotes the base through redact.URL, which
// prints a plain http(s) URL as written. A base with user info, a query or a fragment, and one
// that is no absolute http(s) URL with a host (one that does not parse among them), never reaches
// it: boot refuses each by the setting alone (TestDispatchsURLSettingsRefuseACredentialByTheSettingAlone,
// TestGitHubAPIBaseRefusesAValueThatIsNoHTTPURL).
func TestDevSignInRefusesAnAppKeyThatReachesGitHub(t *testing.T) {
	t.Parallel()
	withKey := &auth.AppConfig{ClientID: "Iv1.app", PEM: "app private key"}
	fromEnv := appCredentialSource{}
	// Unset, the App calls https://api.github.com.
	for base, shown := range map[string]string{
		"":                               "",
		"https://api.github.com":         "https://api.github.com",
		"http://10.0.0.5:9022":           "http://10.0.0.5:9022",
		"https://ghe.example.com/api/v3": "https://ghe.example.com/api/v3",
	} {
		err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": base}), devSignInOrigin, withKey, fromEnv)
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_GITHUB_API_BASE="+strconv.Quote(shown)) || !strings.Contains(err.Error(), "DISPATCH_APP_PEM_B64") {
			t.Errorf("DISPATCH_GITHUB_API_BASE=%q: err = %v, want a refusal naming DISPATCH_GITHUB_API_BASE=%q and DISPATCH_APP_PEM_B64", base, err, shown)
		}
	}
	// The e2e harness points the App at its fake GitHub on 127.0.0.1 (packages/dispatch/e2e/run-server.sh).
	for _, base := range []string{"http://127.0.0.1:9022", "http://localhost:9022", "http://[::1]:9022"} {
		if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": base}), devSignInOrigin, withKey, fromEnv); err != nil {
			t.Errorf("DISPATCH_GITHUB_API_BASE=%s: %v, want a loopback host accepted", base, err)
		}
	}
	// No App, or an App without its private key, signs no App call.
	for _, app := range []*auth.AppConfig{nil, {ClientID: "Iv1.app"}} {
		if err := devSignInLoadedFence(devSignInBoot(t, nil), devSignInOrigin, app, fromEnv); err != nil {
			t.Errorf("App %+v: %v, want accepted", app, err)
		}
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_DEV_SIGNIN": ""}), devSignInOrigin, withKey, fromEnv); err != nil {
		t.Errorf("an App key reaching GitHub without the flag: %v, want accepted", err)
	}
}

// The dashboard origin comes from envoy.json, which main reads after the environment, so the fence
// over loaded values checks it, before anything connects.
func TestDevSignInLoadedFenceRefusesAPublicOrigin(t *testing.T) {
	t.Parallel()
	const public = "https://dispatch.example.com"
	if err := devSignInLoadedFence(devSignInBoot(t, nil), public, nil, appCredentialSource{}); err == nil || !strings.Contains(err.Error(), "DISPATCH_SERVER_URL") {
		t.Errorf("origin %s with the flag: err = %v, want a refusal naming DISPATCH_SERVER_URL", public, err)
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_DEV_SIGNIN": ""}), public, nil, appCredentialSource{}); err != nil {
		t.Errorf("origin %s without the flag: %v, want accepted", public, err)
	}
}

// app.json is where a developer keeps the real App's key, and a loopback base proves only where the
// port is, not that a fake owns it. So with the flag a key from app.json is refused whatever the
// base, naming the file and the environment key that replaces it, while a throwaway key in the
// environment with a loopback fake boots, as packages/dispatch/e2e/run-server.sh's does.
func TestDevSignInRefusesAnAppJSONKeyWhateverTheBase(t *testing.T) {
	t.Parallel()
	const fake = "http://127.0.0.1:9022"
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "app.json")
	if err := os.WriteFile(path, []byte(`{"clientId":"Iv1.file","pem":"app private key"}`), 0o600); err != nil {
		t.Fatalf("write app.json: %v", err)
	}
	app, source, err := loadAppCredentials(envGetter(nil), dataDir)
	if err != nil || app == nil {
		t.Fatalf("loadAppCredentials from app.json: %+v, %v", app, err)
	}
	for _, base := range []string{fake, "http://localhost:9022", "http://[::1]:9022", "", "https://api.github.com"} {
		err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": base}), devSignInOrigin, app, source)
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "DISPATCH_APP_PEM_B64") {
			t.Errorf("a key in app.json, DISPATCH_GITHUB_API_BASE=%q: err = %v, want a refusal naming %s and DISPATCH_APP_PEM_B64", base, err, path)
		}
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_DEV_SIGNIN": ""}), devSignInOrigin, app, source); err != nil {
		t.Errorf("a key in app.json without the flag: %v, want accepted", err)
	}

	_, throwaway := githubapptest.Key(t)
	app, source, err = loadAppCredentials(envGetter(map[string]string{
		"DISPATCH_APP_CLIENT_ID": "Iv1.env",
		"DISPATCH_APP_PEM_B64":   base64.StdEncoding.EncodeToString([]byte(throwaway)),
	}), dataDir)
	if err != nil || app == nil {
		t.Fatalf("loadAppCredentials from the environment: %+v, %v", app, err)
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": fake}), devSignInOrigin, app, source); err != nil {
		t.Errorf("a key in DISPATCH_APP_PEM_B64 with a loopback fake: %v, want accepted", err)
	}
	if err := devSignInLoadedFence(devSignInBoot(t, nil), devSignInOrigin, app, source); err == nil || !strings.Contains(err.Error(), "DISPATCH_APP_PEM_B64") || strings.Contains(err.Error(), path) {
		t.Errorf("a key in DISPATCH_APP_PEM_B64, DISPATCH_GITHUB_API_BASE unset: err = %v, want a refusal naming DISPATCH_APP_PEM_B64 and not %s", err, path)
	}
}

// devSignInBoot resolves devSignInEnvironment(overrides), which the boot fence accepts.
func devSignInBoot(t *testing.T, overrides map[string]string) bootConfig {
	t.Helper()
	boot, err := resolveBootConfig(devSignInEnvironment(overrides))
	if err != nil {
		t.Fatalf("resolveBootConfig(%v): %v", overrides, err)
	}
	return boot
}

func TestListenAddressJoinsAnIPv6LoopbackHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ host, port, want string }{
		{host: "::1", port: "", want: "[::1]:8766"},
		{host: "::1", port: "8799", want: "[::1]:8799"},
		{host: "[::1]", port: "", want: "[::1]:8766"},
		{host: "[::1]", port: "8799", want: "[::1]:8799"},
		{host: "127.0.0.1", port: "8799", want: "127.0.0.1:8799"},
		{host: "127.0.0.1", port: "", want: "127.0.0.1:8766"},
		{host: "", port: "", want: ":8766"},
		{host: "", port: "8799", want: ":8799"},
	} {
		got, err := listenAddress(envGetter(map[string]string{"DISPATCH_LISTEN_HOST": tc.host, "DISPATCH_PORT": tc.port}))
		if err != nil || got != tc.want {
			t.Errorf("host %q port %q: listenAddress = %q, %v; want %q", tc.host, tc.port, got, err, tc.want)
		}
	}
	// 2^64+1000 overflows int: a check that ignores overflow accepts it, and only the bind, after
	// NATS and the migrations, refuses it. It must be refused here, before anything connects.
	for _, port := range []string{"0", "70000", "18446744073709552616"} {
		if got, err := listenAddress(envGetter(map[string]string{"DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": port})); err == nil || !strings.Contains(err.Error(), "DISPATCH_PORT") {
			t.Errorf("port %q: listenAddress = %q, %v; want a refusal naming DISPATCH_PORT", port, got, err)
		}
	}
}

// seedBackfillFile writes an issue holding one file artifact, notes-bin, with version 1 holding
// its bytes in its row, and returns those bytes.
func seedBackfillFile(t *testing.T, database *store.Store) []byte {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FILES', 'Files', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('FILES-1', 'FILES', 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ('FILES-1', 'FILES', 'notes-bin', 'notes.bin', 'file', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	body := []byte("an uploaded file")
	addBackfillVersion(t, database, 1, body, files.SHA256(body))
	return body
}

// addBackfillVersion adds version number of notes-bin, holding content in its row under sha.
func addBackfillVersion(t *testing.T, database *store.Store, number int, content []byte, sha string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		select id, $1, $2, 'application/octet-stream', $3, $4 from artifacts where slug = 'notes-bin'
	`, number, content, len(content), sha); err != nil {
		t.Fatalf("seed version %d: %v", number, err)
	}
}

// rowHoldsBytes reports whether version number of the file holds its bytes in its row.
func rowHoldsBytes(t *testing.T, database *store.Store, number int) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `select content is not null from artifact_versions where number = $1`, number).Scan(&held); err != nil {
		t.Fatalf("read version %d: %v", number, err)
	}
	return held
}

// runBackfillFiles runs envoy-dispatch backfill-files with args against database and bucket
// through runSubcommand, as the command line does, so its store comes from files.Open and the
// process's AWS settings (filestest.ServeS3). It returns its exit code and what it wrote to stdout
// and stderr.
func runBackfillFiles(t *testing.T, database *store.Store, bucket string, args ...string) (int, string) {
	t.Helper()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_FILE_STORE_BUCKET": bucket})
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"backfill-files"}, args...), env, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// runBackfillFilesWithS3 runs backfillFiles with args against database and bucket, its store
// opened on fake's configuration for any bucket name, so a bucket fake does not hold reaches fake
// too. That opener sets and needs no environment variable, which lets a caller run in parallel;
// runBackfillFiles keeps the runSubcommand route. It returns the exit code and what it wrote.
func runBackfillFilesWithS3(database *store.Store, fake *filestest.S3, bucket string, args ...string) (int, string) {
	openStore := func(_ context.Context, setting string) (files.Store, error) {
		return files.NewS3FromConfig(fake.Config(), setting), nil
	}
	var out bytes.Buffer
	code := backfillFiles(context.Background(), args, database.Pool.Config().ConnString(), bucket, openStore, &out)
	return code, out.String()
}

// The backfill-files row passes its arguments to backfillFiles. Without them, this call exits 1
// with "DISPATCH_FILE_STORE_BUCKET is required" rather than refusing the two flags.
func TestTheBackfillFilesSubcommandPassesItsFlagsOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(ctx, []string{"backfill-files", "--verify-only", "--restore"}, envGetter(nil), &stdout, &stderr)
	const want = "backfill-files: --verify-only and --restore cannot both be set\n"
	if code != 2 || stdout.String() != want {
		t.Fatalf("backfill-files --verify-only --restore: exit %d, stdout %q, stderr %q; want exit 2 and stdout %q", code, stdout.String(), stderr.String(), want)
	}
}

// envoy-dispatch backfill-files moves every file row's bytes into the bucket and exits 0, and
// exits 1 when it stops short; --verify-only exits 0 while every moved file reads back and 1 once
// one does not. Those exit codes are what an operator's script reads before it trusts that the
// rows' bytes are safe to have cleared.
func TestBackfillFilesExitsNonZeroUntilEveryFileReadsBackFromTheBucket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const bucket = "example-files-bucket"
	fake := filestest.NewS3Server(t, bucket)
	body := seedBackfillFile(t, database)
	key := files.Key(files.SHA256(body))

	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--verify-everything"); code != 2 {
		t.Fatalf("backfill-files --verify-everything: exit %d, want 2:\n%s", code, out)
	}
	// A bucket that does not answer stops the run before any row is touched.
	if code, out := runBackfillFilesWithS3(database, fake, "example-missing-bucket"); code != 1 || !strings.Contains(out, "not reachable") || !rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files against a missing bucket: exit %d, row holds bytes %t, want exit 1 with the row untouched:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}

	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 0 || rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files: exit %d, row holds bytes %t, want exit 0 with the row cleared:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}
	if _, stored, held := fake.Object(key); !held || !bytes.Equal(stored, body) {
		t.Fatalf("the bucket holds %d bytes under %s (held %t), want the file", len(stored), key, held)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--verify-only"); code != 0 || !strings.Contains(out, "verified=1 bytes=0 failed=0") {
		t.Fatalf("backfill-files --verify-only: exit %d, want 0 with the one file verified:\n%s", code, out)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--verify-only", "--restore"); code != 2 {
		t.Fatalf("backfill-files --verify-only --restore: exit %d, want 2:\n%s", code, out)
	}

	// The rollback writes the bytes back from the bucket; a backfill moves them out again.
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--restore"); code != 0 || !strings.Contains(out, "restored=1") || !rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files --restore: exit %d, row holds bytes %t, want exit 0 with the row filled:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 0 || rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files after a restore: exit %d, row holds bytes %t, want exit 0 with the row cleared again:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}

	fake.DeleteObject(key)
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--verify-only"); code != 1 || !strings.Contains(out, "failed=1") {
		t.Fatalf("backfill-files --verify-only with the object gone: exit %d, want 1 naming the failure:\n%s", code, out)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--restore"); code != 1 || !strings.Contains(out, "FAILED version") || rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files --restore with the object gone: exit %d, row holds bytes %t, want exit 1 with the row left empty:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}

	// A row whose bytes do not match its hash is named and passed over: exit 1, the row untouched,
	// and every other row still moved.
	addBackfillVersion(t, database, 2, []byte("other bytes"), files.SHA256(body))
	addBackfillVersion(t, database, 3, []byte("sound bytes"), files.SHA256([]byte("sound bytes")))
	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 1 || !strings.Contains(out, "FAILED version") || !rowHoldsBytes(t, database, 2) || rowHoldsBytes(t, database, 3) {
		t.Fatalf("backfill-files over a row it cannot move: exit %d, corrupt row holds bytes %t, sound row holds bytes %t, want exit 1 with the corrupt row untouched and the sound row moved:\n%s", code, rowHoldsBytes(t, database, 2), rowHoldsBytes(t, database, 3), out)
	}
}

// envoy-dispatch backfill-files moves no row while a live server process stores no file in a
// bucket, since that process serves a file only from its row: it exits 1 naming each such
// process, one started without DISPATCH_FILE_STORE_BUCKET and one of a build that predates the
// fleet columns, which registers no file_store. --verify-only and --restore, which take no bytes
// out of a row, still run. Once those rows lapse, the backfill moves the row.
func TestBackfillFilesRefusesWhileAProcessWithoutABucketIsLive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const bucket = "example-files-bucket"
	fake := filestest.NewS3Server(t, bucket)
	ctx := context.Background()
	seedBackfillFile(t, database)
	var bucketless, older string
	// The bucketless process is this build's, started without DISPATCH_FILE_STORE_BUCKET, so its
	// row names this build's owner lock protocol (processes.Register).
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable, file_store, owner_lock_protocol)
		values (gen_random_uuid(), 'bucketless0commit', '{fingerprint}', 1, 1, false, $1) returning instance::text`,
		store.OwnerLockProtocol).Scan(&bucketless); err != nil {
		t.Fatalf("add a bucketless server process: %v", err)
	}
	// A build that predates the fleet columns predates the owner lock protocol too: its row reads 0.
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, signing_keys) values (gen_random_uuid(), 'older0commit', '{fingerprint}')
		returning instance::text`).Scan(&older); err != nil {
		t.Fatalf("add a server process of a build that predates the fleet columns: %v", err)
	}

	code, out := runBackfillFilesWithS3(database, fake, bucket)
	if code != 1 || !rowHoldsBytes(t, database, 1) || !strings.Contains(out, bucketless) || !strings.Contains(out, older) {
		t.Fatalf("backfill-files beside live processes without a bucket: exit %d, row holds bytes %t, want exit 1 naming %s and %s with the row untouched:\n%s",
			code, rowHoldsBytes(t, database, 1), bucketless, older, out)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--verify-only"); code != 0 {
		t.Fatalf("backfill-files --verify-only beside them: exit %d, want 0:\n%s", code, out)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket, "--restore"); code != 0 {
		t.Fatalf("backfill-files --restore beside them: exit %d, want 0:\n%s", code, out)
	}

	if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '1 hour'`); err != nil {
		t.Fatalf("let the processes lapse: %v", err)
	}
	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 0 || rowHoldsBytes(t, database, 1) {
		t.Fatalf("backfill-files once they lapsed: exit %d, row holds bytes %t, want exit 0 with the row cleared:\n%s", code, rowHoldsBytes(t, database, 1), out)
	}
}

// runKeywordVersionsRestore runs envoy-dispatch keyword-versions-restore against database and
// returns its exit code and what it wrote to stdout and stderr.
func runKeywordVersionsRestore(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"keyword-versions-restore"}, env, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// envoy-dispatch keyword-versions-restore is the rollback of the keyword table's spec vectors: it
// writes each issue version the pass narrowed whole again and deletes every mark. The test runs the
// subcommand as the binary does (runKeywordVersionsRestore) over a fixture of short specs that
// holds each kind of version the pass and the restore handle, and a comment, a message and an ask
// (textversionstest.WriteVersionKinds), filled with every row whole (textversions.FillToHorizon):
// a clone of restoreTemplate, which the binary writes and fills once, before the tests. It has four
// leaves over that one database, each starting from the state the one before it leaves, so each
// runs only where the one before it passed.
//
// The first sweeps the fixture (textversions.SweepToEnd): the sweep narrows replaced versions and
// marks them 'version', and keeps whole, marked 'row', the rows of the version whose stored
// document vector differs and of the version with no markdown. At each cut of the fixture the
// relation a search at a past time reads (store.TextVersions) answers the same issue versions with
// the same vectors after the sweep as with every row whole.
//
// The second registers a live process of this build (processes.Register), whose pass would narrow
// each version again, beside none of an earlier build: the restore exits 1 naming that process's
// id and commit, and writes no row and deletes no mark.
//
// Before the third, the parent holds every pass with a process of the earlier build
// (textversionstest.HoldSpecVectors), beside which the restore runs from then on. The third takes
// away the vector of the spec version a row in the middle of the marks names: the restore writes
// every other row marked 'version' whole and exits 1 naming each row that names the gone vector,
// which keeps its mark. The fixture's narrowed rows fit one batch of the restore's default bounds,
// so it writes them in one transaction: the check of that fails only where the rows bound is
// lowered below their count or the byte bound below their bytes, a zero byte bound among them. A
// zero rows bound would make each batch read no mark, so the restore would never end.
// textversions' TestTheRestoreWritesInBatchesWithinItsBounds proves the batches themselves, with
// low bounds.
//
// The fourth gives the vector back: a run writes the rows that name it and exits 0, and the next
// writes nothing. No mark is left, each row of the table, the posts' rows included, holds the
// vector it held before the sweep, and each cut answers as with every row whole.
//
// The registration and the hold both stand until the parent test ends, whose cleanups deregister
// and delete them: a hold deleted when the third leaf ends would leave the fourth beside the process
// of this build alone, which the restore refuses. Each run's line counts no mark of a table a reset
// emptied (stale=0): every mark carries the token of the cursor row the fill wrote.
func TestKeywordVersionsRestoreWritesEachWholeVectorBack(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, restoreTemplate)
	parent := t
	// What a leaf leaves for the ones after it: the md5 of each row's vector with every row whole
	// and after the sweep, the fixture's cuts and the issue versions at each with every row whole,
	// the rows marked 'version', and the spec version whose vector the third leaf takes away, with
	// its markdown and the rows that name it.
	var (
		whole, sweptVectors map[string]string
		cuts                []time.Time
		atCuts              []string
		narrowed            []string
		artifact, markdown  string
		number              int
		gone                []string
	)

	if !t.Run("the sweep narrows each replaced version and every cut answers as with each row whole", func(t *testing.T) {
		ctx := t.Context()
		whole = textversionstest.RowVectors(t, database)
		cuts = keywordFixtureCuts(t, database)
		atCuts = issueVersionsAtCuts(t, database, cuts)
		swept, err := textversions.SweepToEnd(ctx, database)
		if err != nil || swept.Narrowed == 0 || swept.KeptWhole == 0 {
			t.Fatalf("the sweep did %+v, %v; want rows narrowed and rows kept whole", swept, err)
		}
		requireIssueVersionsAtCuts(t, database, cuts, atCuts, "after the sweep")
		narrowed = textversionstest.MarkedKeys(t, database, "version")
		kept := textversionstest.MarkedKeys(t, database, "row")
		if len(narrowed) != swept.Narrowed || len(kept) != swept.KeptWhole {
			t.Fatalf("the sweep narrowed %d rows and kept %d whole; the table holds %d marked 'version' and %d marked 'row'",
				swept.Narrowed, swept.KeptWhole, len(narrowed), len(kept))
		}
		for _, special := range []struct {
			what    string
			version textversionstest.SpecVersion
		}{{"a differing stored document vector", restoreKinds.Differing}, {"no markdown", restoreKinds.NoMarkdown}} {
			marks := keywordSpecVersionMarks(t, database, special.version)
			if len(marks) == 0 || slices.ContainsFunc(marks, func(mark string) bool { return !strings.HasSuffix(mark, "=row") }) {
				t.Errorf("the issue rows that name the version with %s (%+v) are marked %v; want one or more, each 'row'", special.what, special.version, marks)
			}
		}
		sweptVectors = textversionstest.RowVectors(t, database)
		t.Logf("the sweep narrowed %d rows and kept %d whole; %d cuts compared", swept.Narrowed, swept.KeptWhole, len(cuts))
	}) {
		return
	}

	if !t.Run("beside a live process of this build it refuses and writes nothing", func(t *testing.T) {
		// A live process of this build, and none of an earlier build: its pass would narrow again.
		// It is deregistered when the parent test ends, so the later leaves restore beside it too.
		const commit = "restore0commit"
		registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
			Commit: commit, SigningKeys: []string{"keyword-versions-restore-test-key"},
		})
		if err != nil {
			t.Fatalf("register a live server process of this build: %v", err)
		}
		parent.Cleanup(func() {
			if err := registration.Deregister(context.Background()); err != nil {
				parent.Errorf("deregister the live server process of this build: %v", err)
			}
		})
		code, out := runKeywordVersionsRestore(t, database)
		if code != 1 || !strings.Contains(out, "keyword-versions-restore: written=0 failed=0 stale=0\n") ||
			!strings.Contains(out, "keyword-versions-restore: refused: ") || !strings.Contains(out, registration.ID+" (commit "+commit+", started ") {
			t.Fatalf("keyword-versions-restore beside a live process of this build: exit %d, want exit 1 naming %s (commit %s) and writing nothing:\n%s",
				code, registration.ID, commit, out)
		}
		if !maps.Equal(textversionstest.RowVectors(t, database), sweptVectors) || !slices.Equal(textversionstest.MarkedKeys(t, database, "version"), narrowed) {
			t.Fatalf("keyword-versions-restore wrote while it refused:\n%s", out)
		}
		t.Logf("the refused run printed:\n%s", out)
	}) {
		return
	}

	// From here on a process of the earlier build holds every pass, so the restore runs beside it.
	// The hold is the parent test's, whose cleanup deletes its row, so the fourth leaf restores
	// beside it too.
	textversionstest.HoldSpecVectors(t, database)

	if !t.Run("with one spec vector gone it writes every other narrowed version in one transaction and names the rows it left", func(t *testing.T) {
		ctx := t.Context()
		// The spec version a row in the middle of the marks names loses its vector first, with the
		// markdown its trigger makes it of, as TestTheSpecVectorSweepNamesAVectorThatChanged takes
		// one away.
		middle := narrowed[len(narrowed)/2]
		if err := database.Pool.QueryRow(ctx, `
			select v.spec_artifact_id::text, v.spec_version, av.markdown
			  from search_text_versions v join artifact_versions av on av.artifact_id = v.spec_artifact_id and av.number = v.spec_version
			 where v.kind = 'issue' and v.id || '/' || v.event_seq = $1`, middle).Scan(&artifact, &number, &markdown); err != nil {
			t.Fatalf("read the spec version %s names: %v", middle, err)
		}
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(s.id || '/' || s.event_seq order by s.id, s.event_seq)
			  from search_text_versions_spec s join search_text_versions v on v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
			 where s.spec_vector = 'version' and v.spec_artifact_id = $1::uuid and v.spec_version = $2`, artifact, number).Scan(&gone); err != nil {
			t.Fatalf("read the rows that name spec version %d of %s: %v", number, artifact, err)
		}
		if len(gone) == 0 || len(gone) > 10 {
			t.Fatalf("%d rows marked 'version' name spec version %d of %s (%v); the line names ten at most, and the test needs one to ten", len(gone), number, artifact, gone)
		}
		if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = null where artifact_id = $1::uuid and number = $2`, artifact, number); err != nil {
			t.Fatalf("take away the vector of spec version %d of %s: %v", number, artifact, err)
		}
		code, out := runKeywordVersionsRestore(t, database)
		want := fmt.Sprintf("keyword-versions-restore: written=%d failed=%d stale=0 failed_rows=%s\n", len(narrowed)-len(gone), len(gone), strings.Join(gone, ","))
		if code != 1 || !strings.Contains(out, want) {
			t.Fatalf("keyword-versions-restore with spec version %d of %s gone: exit %d, want exit 1 and the line %q:\n%s", number, artifact, code, want, out)
		}
		left := textversionstest.MarkedKeys(t, database, "version")
		if !slices.Equal(left, gone) || len(textversionstest.MarkedKeys(t, database, "row")) != 0 {
			t.Fatalf("after the restore the table holds the 'version' marks %v and %d 'row' marks; want the marks of %v alone",
				left, len(textversionstest.MarkedKeys(t, database, "row")), gone)
		}
		t.Logf("the run with a spec vector gone printed:\n%s", out)

		// The rows it wrote, all in the one transaction of its one batch: the fixture's narrowed
		// rows fit one batch of the restore's default bounds (textversions' newFiller).
		var written []string
		for _, key := range narrowed {
			if !slices.Contains(left, key) {
				written = append(written, key)
			}
		}
		var transactions int
		if err := database.Pool.QueryRow(ctx, `
			select count(distinct v.xmin::text)
			  from search_text_versions v
			 where v.kind = 'issue' and v.id || '/' || v.event_seq = any($1::text[])`,
			written).Scan(&transactions); err != nil {
			t.Fatalf("read the transactions that wrote the restored rows: %v", err)
		}
		if transactions != 1 {
			t.Errorf("the restore wrote %d rows in %d transactions; want one, since they fit one batch of the restore's default bounds", len(written), transactions)
		}
	}) {
		return
	}

	t.Run("with the vector back it writes those rows, then nothing, and each row and each cut is as before the sweep", func(t *testing.T) {
		// The vector back, as its trigger makes it: a run writes the rows that name it, and the next
		// has nothing left to write.
		if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`, artifact, number, markdown); err != nil {
			t.Fatalf("give spec version %d of %s its markdown back: %v", number, artifact, err)
		}
		code, out := runKeywordVersionsRestore(t, database)
		if want := fmt.Sprintf("keyword-versions-restore: written=%d failed=0 stale=0\n", len(gone)); code != 0 || !strings.Contains(out, want) {
			t.Fatalf("keyword-versions-restore with the vector back: exit %d, want exit 0 and the line %q:\n%s", code, want, out)
		}
		if code, out := runKeywordVersionsRestore(t, database); code != 0 || !strings.Contains(out, "keyword-versions-restore: written=0 failed=0 stale=0\n") {
			t.Fatalf("keyword-versions-restore over a table with no mark: exit %d, want exit 0 writing nothing:\n%s", code, out)
		}
		if marks := len(textversionstest.MarkedKeys(t, database, "version")) + len(textversionstest.MarkedKeys(t, database, "row")); marks != 0 {
			t.Fatalf("after the restore the table holds %d marks; want none", marks)
		}
		restored := textversionstest.RowVectors(t, database)
		kinds := map[string]int{}
		var differing []string
		for key, vector := range whole {
			kind, _, _ := strings.Cut(key, "/")
			kinds[kind]++
			if restored[key] != vector {
				differing = append(differing, key)
			}
		}
		slices.Sort(differing)
		if len(differing) > 0 || len(restored) != len(whole) {
			t.Errorf("after the restore the table holds %d rows, of which %d hold another vector than before the sweep (the first: %v); want its %d rows each as it was",
				len(restored), len(differing), differing[:min(len(differing), 10)], len(whole))
		}
		// The posts' rows are among those compared: the restore writes issue rows alone, and leaves
		// each of theirs as the fill wrote it.
		for _, post := range []string{"comment", "message", "ask"} {
			if kinds[post] == 0 {
				t.Errorf("the table held no %s row before the sweep (its rows by kind: %v); the fixture must hold one", post, kinds)
			}
		}
		requireIssueVersionsAtCuts(t, database, cuts, atCuts, "after the restore")
		t.Logf("once the vector was back the restore wrote %d rows; each row, by kind %v, holds its vector from before the sweep; %d cuts compared",
			len(gone), kinds, len(cuts))
	})
}

// keywordSpecVersionMarks is the mark search_text_versions_spec holds for each issue row of the
// keyword table that names version, in key order, each as "<key>/<event_seq>=<mark>", the mark
// empty for a row it does not mark.
func keywordSpecVersionMarks(t *testing.T, database *store.Store, version textversionstest.SpecVersion) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select v.id || '/' || v.event_seq || '=' || coalesce(s.spec_vector, '')
		  from search_text_versions v
		  left join search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq
		 where v.kind = 'issue' and v.id = $1 and v.spec_artifact_id = $2::uuid and v.spec_version = $3
		 order by v.id, v.event_seq`, version.Issue, version.Artifact, version.Number)
	if err != nil {
		t.Fatalf("read the marks of the issue rows that name %+v: %v", version, err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks of the issue rows that name %+v: %v", version, err)
	}
	return marks
}

// keywordFixtureCuts is the time of each event of database's log, in order: each a cut of the
// fixture, at which the version each item's event started holds.
func keywordFixtureCuts(t *testing.T, database *store.Store) []time.Time {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct created_at from events order by 1`)
	if err != nil {
		t.Fatalf("read the events' times: %v", err)
	}
	cuts, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(cuts) == 0 {
		t.Fatalf("read the events' times: %d, %v; want some", len(cuts), err)
	}
	return cuts
}

// issueVersionsAtCuts is, at each of cuts, the issue versions the relation a search at a past
// time reads answers (store.TextVersions) with the md5 of the search each answers, which the
// statement matches and ranks on: one line a cut, each version as "<key>/<event_seq>=<md5>".
func issueVersionsAtCuts(t *testing.T, database *store.Store, cuts []time.Time) []string {
	t.Helper()
	answers := make([]string, len(cuts))
	for index, cut := range cuts {
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(r.id || '/' || r.event_seq || '=' || md5(r.search::text), ',' order by r.id, r.event_seq), '')
			  from `+store.TextVersions{Cut: cut}.SQL()+` r
			 where r.kind = 'issue'`).Scan(&answers[index]); err != nil {
			t.Fatalf("read the issue versions at %s: %v", cut, err)
		}
	}
	return answers
}

// requireIssueVersionsAtCuts fails the test, naming the first cuts where it differs, unless the
// relation answers at each of cuts what want holds (issueVersionsAtCuts).
func requireIssueVersionsAtCuts(t *testing.T, database *store.Store, cuts []time.Time, want []string, when string) {
	t.Helper()
	got := issueVersionsAtCuts(t, database, cuts)
	var differing []string
	for index, cut := range cuts {
		if got[index] != want[index] {
			differing = append(differing, cut.UTC().Format(time.RFC3339Nano))
		}
	}
	if len(differing) > 0 {
		t.Errorf("%s the relation answers %d of the fixture's %d cuts otherwise than with every row whole, the first at %v",
			when, len(differing), len(cuts), differing[:min(len(differing), 5)])
	}
}

func TestExplainMigrateErrorNamesTheDeploymentBootstrapOnAVectorPermissionDenial(t *testing.T) {
	t.Parallel()
	pgErr := &pgconn.PgError{Code: "42501", Message: `permission denied to create extension "vector"`}
	original := fmt.Errorf("apply migration 72: execute migration: migration 0072_embeddings_core.up.sql: %w", pgErr)
	explained := explainMigrateError(original)
	if !errors.Is(explained, original) {
		t.Fatalf("explainMigrateError does not wrap the original error (errors.Is fails)")
	}
	if !strings.Contains(explained.Error(), "deployment's bootstrap") {
		t.Errorf("explainMigrateError(%v) = %v, want it to name the deployment bootstrap", original, explained)
	}
}

// A pg_textsearch migration error keeps Postgres's words and names the server setup needed
// when the extension is unavailable or its library is not preloaded.
func TestExplainMigrateErrorNamesWhatTheServerNeedsForPgTextsearch(t *testing.T) {
	t.Parallel()
	for name, pgErr := range map[string]*pgconn.PgError{
		"no pg_textsearch on the server": {Code: "0A000", Message: `extension "pg_textsearch" is not available`},
		"its library not preloaded": {Code: "P0001",
			Message: "pg_textsearch library not loaded. Add pg_textsearch to shared_preload_libraries and restart."},
	} {
		t.Run(name, func(t *testing.T) {
			original := fmt.Errorf("apply migration 20261208053027: execute migration: migration 20261208053027_pg_textsearch.up.sql: %w", pgErr)
			explained := explainMigrateError(original)
			if !errors.Is(explained, original) {
				t.Fatalf("explainMigrateError does not wrap the original error (errors.Is fails)")
			}
			for _, want := range []string{"shared_preload_libraries", "cloudsql.enable_pg_textsearch"} {
				if !strings.Contains(explained.Error(), want) {
					t.Errorf("explainMigrateError(%v) = %v, want it to name %s", original, explained, want)
				}
			}
		})
	}
}

func TestExplainMigrateErrorPassesThroughAnUnrelatedMigrationFailure(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"a different SQLSTATE entirely": fmt.Errorf(
			"apply migration 42: execute migration: migration 0042_something.up.sql: %w",
			&pgconn.PgError{Code: "42P01", Message: `relation "widgets" does not exist`},
		),
		"42501 but not about the vector extension": fmt.Errorf(
			"apply migration 43: execute migration: migration 0043_other.up.sql: %w",
			&pgconn.PgError{Code: "42501", Message: `permission denied for table widgets`},
		),
		"0A000 about another extension": fmt.Errorf(
			"apply migration 44: execute migration: migration 0044_other.up.sql: %w",
			&pgconn.PgError{Code: "0A000", Message: `extension "widgets" is not available`},
		),
		"P0001 raised by another statement": fmt.Errorf(
			"apply migration 45: execute migration: migration 0045_other.up.sql: %w",
			&pgconn.PgError{Code: "P0001", Message: `a widget must have a name`},
		),
		"no PgError in the chain at all": errors.New(
			`apply migration 72: execute migration: migration 0072_embeddings_core.up.sql: ERROR: permission denied to create extension "vector"`,
		),
	}
	for name, original := range cases {
		t.Run(name, func(t *testing.T) {
			if got := explainMigrateError(original); got != original {
				t.Errorf("explainMigrateError(%v) = %v, want the original error unchanged", original, got)
			}
		})
	}
	if explainMigrateError(nil) != nil {
		t.Error("explainMigrateError(nil) is not nil")
	}
}

// ───── the keyword fill ─────────────────────────────────────────────────────

// The lines the keyword fill (textversions.Run) logs as it takes its hold and as it stands by for
// the hold of another process, and the line a process logs at boot when DISPATCH_SEARCH_FILL=off
// keeps it from starting the fill. This file and the multiprocess rows (multiprocess_test.go) read
// them. The deferral is written out here rather than taken from startup_database.go's searchFillDeferredLine,
// so the test holds the text an operator reads in the boot log.
const (
	keywordFillTookLine     = `msg="dispatch: the keyword fill took its hold; this process fills the keyword table"`
	keywordFillStandbyLine  = `msg="dispatch: another process holds the keyword fill's hold; standing by"`
	keywordFillDeferredLine = `msg="dispatch: the keyword fill is deferred; this process fills no keyword table" setting=DISPATCH_SEARCH_FILL value=off`
)

// quickProcessHeartbeat is the registry pace (DISPATCH_TEST_PROCESS_HEARTBEAT) of a test process
// that waits for the registry to admit or refuse it, in place of production's five seconds: the
// live window stays three beats of it (cmd/dispatch/startup_preflight.go), so a refused process waits four
// seconds for its refuser to lapse where a deployment's waits twenty, and a killed process's row
// lapses three seconds after its last beat where a deployment's lapses fifteen. A test at this
// pace waits no production period out, and the order of the registry's steps is the same at
// either pace.
const quickProcessHeartbeat = time.Second

// A process that the registry of live server processes refuses writes no keyword version. A live
// peer does not share the signing keys of the process, so the process waits for admission
// (processes.Register: until a live window and a heartbeat after its first refusal, at
// quickProcessHeartbeat's pace), serves nothing and exits 1. Its keyword fill starts only after
// the registry admits it: the pause of the fill reads the answers reads that this process serves,
// and a process that is not admitted serves none. So for the whole wait, and after the exit, the
// fill has no hold, no row and no cursor, although 200 events wait for their rows.
func TestAProcessTheRegistryRefusesWritesNoKeywordVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writeKeywordFillComments(t, database, 200)
	// The heartbeat of the peer is an hour ahead of the database's clock, so the peer stays live
	// (processes.Live) for the whole test with no heartbeat of its own. The peer has the owner
	// lock protocol of this build, as a peer of this build registers it (processes.admit), so the
	// process does not find an earlier build in the fleet.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'peer0commit', '{a-fingerprint-this-process-does-not-hold}', now() + interval '1 hour', $1)`,
		store.OwnerLockProtocol); err != nil {
		t.Fatalf("add a live peer that does not share the keys of the process: %v", err)
	}

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		SigningKey: "a-key-the-peer-does-not-share",
		Env:        map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickProcessHeartbeat.String()},
	})
	process.waitForLog(t, 30*time.Second, registryRefusalLine)
	observed := time.Now()
	// The process's live window and its whole wait (processes.Register), at its own pace.
	liveWindow := 3 * quickProcessHeartbeat
	wait := liveWindow + quickProcessHeartbeat
	// The test reads the database every 250 ms until the process exits, so it sees each moment of
	// the wait in which a fill could take the hold and write; each read counts three tables, too
	// costly to ask a hundred times a second.
	testwait.UntilPolling(t, 250*time.Millisecond, "the refused process to exit after its first refusal", func() (withOutput[time.Duration], bool) {
		since := time.Since(observed)
		requireNoKeywordFillWrite(t, database, fmt.Sprintf("%v into the wait for admission", since.Round(time.Millisecond)))
		exited := false
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		return readWith(since, process.Output), exited
	})
	gaveUpLine := []string{`msg="dispatch: register this server process"`, "signing key set does not match a live server process"}
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.logged(gaveUpLine...) {
		t.Fatalf("the refused process exited %d; want 1, with the refusal of the registry logged:\n%s", code, process.Output.String())
	}
	// Measure the admission wait by the process's own log timestamps. The test's observations
	// above are no part of it: a loaded runner can stretch them either way.
	gaveUpAt := process.loggedAt(t, gaveUpLine...)
	if waited := gaveUpAt.Sub(process.loggedAt(t, registryRefusalLine)); waited < liveWindow {
		t.Fatalf("the refused process gave up %v after its first refusal; the wait is a live window and a heartbeat, %v, and the test needs at least the window, %v:\n%s",
			waited.Round(time.Millisecond), wait, liveWindow, process.Output.String())
	}

	requireNoKeywordFillWrite(t, database, "after the refused process exited")
	for _, line := range []string{keywordFillTookLine, keywordFillStandbyLine} {
		if process.logged(line) {
			t.Fatalf("the refused process logged %s; want a keyword fill that never started:\n%s", line, process.Output.String())
		}
	}
}

// requireNoKeywordFillWrite fails the test when the keyword fill took its hold or wrote: a
// duty_holds row of the hold of the fill, a row of the keyword table, or a cursor row, whatever
// event the cursor row names (a row at event 0 is a write as much as one at event 50). when says
// at which moment the test reads them.
func requireNoKeywordFillWrite(t *testing.T, database *store.Store, when string) {
	t.Helper()
	if writes := readKeywordFillWrites(t, database); writes != (keywordFillWrites{}) {
		t.Fatalf("%s, the keyword fill has %d holds, %d rows and %d cursor rows; want none of each", when, writes.holds, writes.rows, writes.cursors)
	}
}

// keywordFillWrites counts what the keyword fill takes and writes: the duty_holds rows of its hold
// (search-text-versions-fill), the rows of search_text_versions, and the rows of
// search_text_versions_fill, the table of its cursor.
type keywordFillWrites struct{ holds, rows, cursors int }

// readKeywordFillWrites reads keywordFillWrites in one statement.
func readKeywordFillWrites(t *testing.T, database *store.Store) keywordFillWrites {
	t.Helper()
	var writes keywordFillWrites
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from duty_holds where name = 'search-text-versions-fill'),
		       (select count(*) from search_text_versions),
		       (select count(*) from search_text_versions_fill)`).Scan(&writes.holds, &writes.rows, &writes.cursors); err != nil {
		t.Fatalf("read the hold, the rows and the cursor row of the keyword fill: %v", err)
	}
	return writes
}

// writeKeywordFillComments commits count comment.created events of textversionstest.Issue, each a
// new comment and so one version, appended through the broker as the routes append them, at most
// 500 to a transaction of their own (textversionstest.CommitEvents), and answers their ids in
// order.
func writeKeywordFillComments(t *testing.T, database *store.Store, count int) []int64 {
	t.Helper()
	broker := events.NewBroker()
	issue := textversionstest.Issue
	actor := model.Actor{Kind: "user", ID: "alice"}
	ids := make([]int64, 0, count)
	for written := 0; written < count; {
		inThisOne := min(count-written, 500)
		comments := make([]model.Event, 0, inThisOne)
		for n := range inThisOne {
			body := fmt.Sprintf("The signing keys of region %d rotate on Monday.", written+n)
			comments = append(comments, model.Event{IssueKey: &issue, Type: "comment.created", Actor: actor,
				Payload: map[string]any{"id": uuid.NewString(), "issue_key": issue, "body": body}})
		}
		ids = append(ids, textversionstest.CommitEvents(t, database, broker, comments...)...)
		written += inThisOne
	}
	return ids
}

// keywordFillTablesEmpty is the end of the deferral line of a process booted with
// DISPATCH_SEARCH_FILL=off on a database where neither table the keyword fill writes holds a row
// (searchFillTableRows).
const keywordFillTablesEmpty = "search_text_versions_rows=none search_text_versions_fill_rows=none"

// DISPATCH_SEARCH_FILL decides whether a serving process starts the keyword fill. Booted with it
// off, a process that the registry of live server processes admitted, and so serves, logs once
// that the fill is deferred, saying that neither table the fill writes holds a row, and for three
// standby retries (DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY, shortened so that a fill that started
// anyway and was refused the hold at first has tried again twice) takes no hold of the fill's and
// writes no row and no cursor row, though 50 events wait for their rows and 50 more are written
// while it serves. Booted with it on, on a database of its own holding the same events, a process
// takes the hold, writes every event's row and the cursor row, and logs no deferral; the same read
// that finds none of them in the off row counts each of them there.
func TestDispatchSearchFillDecidesWhetherTheKeywordFillStarts(t *testing.T) {
	t.Parallel()
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		writeKeywordFillComments(t, database, 50)
		// Half a second gives a retry time to reach Postgres without making the three-retry watch long.
		const standbyRetry = 500 * time.Millisecond
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
			"DISPATCH_SEARCH_FILL":                    "off",
			"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": standbyRetry.String(),
		}})
		process.waitHealthy(t)
		awaitRegistryAdmission(t, database, process)
		writeKeywordFillComments(t, database, 50)
		testwait.Span(t, 3*standbyRetry, "No test state can show that the fill never started. "+
			"The child process is outside synctest. The off path writes nothing after its deferral "+
			"line that a later action could read. A fill that starts anyway tries for the hold "+
			"immediately and retries within one standby interval.")
		requireNoKeywordFillWrite(t, database, "at the end of the watch")
		if lines := process.logLines(keywordFillDeferredLine); len(lines) != 1 {
			t.Fatalf("the process logged the deferral %d times; want once:\n%s", len(lines), process.Output.String())
		}
		if !process.logged(keywordFillDeferredLine + " " + keywordFillTablesEmpty) {
			t.Fatalf("the deferral does not end with %s, though neither table holds a row:\n%s", keywordFillTablesEmpty, process.Output.String())
		}
		for _, line := range []string{keywordFillTookLine, keywordFillStandbyLine} {
			if process.logged(line) {
				t.Fatalf("the process logged %s; want a keyword fill that never started:\n%s", line, process.Output.String())
			}
		}
	})
	t.Run("on", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		before := writeKeywordFillComments(t, database, 50)
		process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_SEARCH_FILL": "on"}})
		process.waitHealthy(t)
		process.awaitLog(t, keywordFillTookLine)
		after := writeKeywordFillComments(t, database, 50)
		textversionstest.AwaitRowsUntil(t, database, append(before, after...), nil)
		if writes := readKeywordFillWrites(t, database); writes.holds == 0 || writes.rows == 0 || writes.cursors == 0 {
			t.Fatalf("the fill wrote every event's row, and the read counts %d holds, %d rows and %d cursor rows; want each above 0", writes.holds, writes.rows, writes.cursors)
		}
		if process.logged(keywordFillDeferredLine) {
			t.Fatalf("the process logged the deferral with DISPATCH_SEARCH_FILL=on:\n%s", process.Output.String())
		}
	})
}

// searchFillTableRows answers the deferral line's fields, one read per table the keyword fill
// writes. On a migrated database that no fill has written, both say none. A row of the keyword
// table makes its field some and leaves the cursor's none, and the cursor's row alone does the
// reverse. A table the read cannot read, here the keyword table dropped, makes its field unknown
// with the read's error, and the cursor's field still reads. The steps run in order on one
// database, each on what the one before left. The client's deadline of each read is on a fake
// clock the row never moves, so no clock ends a read here and the shared wait's end
// (testwait.Context) bounds one that hangs.
func TestTheKeywordFillDeferralSaysWhetherEachTableHoldsARow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	unmoved := clocktest.New(time.Now())
	for _, step := range []struct {
		name       string
		statements []string
		want       string
	}{
		{"no row in either table", nil, keywordFillTablesEmpty},
		{"a row of the keyword table", []string{`
			insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ('comment', 'a-comment', 'PROJ', 1, 1, now(), 'the signing keys rotate', 'event', to_tsvector('simple', 'the signing keys rotate'))`},
			"search_text_versions_rows=some search_text_versions_fill_rows=none"},
		{"the cursor's row alone", []string{
			`delete from search_text_versions`,
			`insert into search_text_versions_fill (id, event_id, rules) values (1, 0, 1)`},
			"search_text_versions_rows=none search_text_versions_fill_rows=some"},
		{"the keyword table dropped", []string{`drop table search_text_versions`},
			`search_text_versions_rows=unknown search_text_versions_rows_error=ERROR: relation "public.search_text_versions" does not exist (SQLSTATE 42P01) search_text_versions_fill_rows=some`},
	} {
		for _, statement := range step.statements {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %s: %v", step.name, statement, err)
			}
		}
		if got := deferralFields(searchFillTableRows(testwait.Context(t), database.Pool, unmoved, searchFillBounds(0))); got != step.want {
			t.Errorf("%s: the deferral's fields are\n  %s\nwant\n  %s", step.name, got, step.want)
		}
	}
}

// A failed read of a table the keyword fill writes does not stop the boot. Booted with
// DISPATCH_SEARCH_FILL=off on a database whose keyword table was dropped and whose cursor holds its
// row, a process logs the deferral once, saying the keyword table is unknown with the read's error
// and the cursor holds a row, and then serves: it answers its health check and the registry of
// live server processes admits it.
func TestATableTheKeywordFillDeferralCannotReadDoesNotStopTheBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into search_text_versions_fill (id, event_id, rules) values (1, 0, 1)`,
		`drop table search_text_versions`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_SEARCH_FILL": "off"}})
	process.waitHealthy(t)
	awaitRegistryAdmission(t, database, process)
	want := keywordFillDeferredLine + ` search_text_versions_rows=unknown search_text_versions_rows_error="ERROR: relation \"public.search_text_versions\" does not exist (SQLSTATE 42P01)" search_text_versions_fill_rows=some`
	if lines := process.logLines(keywordFillDeferredLine); len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Fatalf("the process logged the deferral %d times; want once, holding\n  %s\nin:\n%s", len(lines), want, process.Output.String())
	}
}

// quickSearchFillLockTimeout is the lock timeout of the keyword fill's deferral reads in the two
// rows below (DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT), in place of a deployment's five seconds: each
// row waits a lock or a statement out three times, in the test's own reads and in the boot, and the
// bounds' margins are a deployment's at either length (searchFillBounds), which is what each row
// is about. quickSearchFill is the bounds the test's own reads take.
const quickSearchFillLockTimeout = 500 * time.Millisecond

var quickSearchFill = searchFillBounds(quickSearchFillLockTimeout)

// quickSearchFillEnv is the environment of a process booted with the keyword fill off and
// quickSearchFill's lock and statement timeouts, with the client's deadline on each read of its
// deferral line staged past the run (DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT), so only Postgres's own
// timeouts end those reads however slowly a loaded machine dials.
var quickSearchFillEnv = map[string]string{
	"DISPATCH_SEARCH_FILL":                   "off",
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quickSearchFillLockTimeout.String(),
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
}

// A lock on a table the keyword fill writes ends the read at the server, and the boot goes on.
// Another connection holds ACCESS EXCLUSIVE on search_text_versions_fill in a transaction it keeps
// open for the whole test. searchFillTableRows then gives the cursor's table unknown with
// Postgres's own lock timeout (55P03) and the keyword table still none, and a read of the cursor's
// table alone ends with 55P03 under a lock timeout shorter than the client's deadline; once it
// returned, no backend of the database waits for a lock on the cursor's table, though the lock is
// still held. A process booted with DISPATCH_SEARCH_FILL=off under the same lock logs the same
// fields once, then serves: it answers its health check and the registry of live server processes
// admits it, and still no backend waits for the lock. Every read here, the process's included,
// runs at quickSearchFill's lock and statement timeouts. The client's deadline of each read here
// is on a fake clock the row never moves, and the process's is staged past the run
// (DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT), so only Postgres's own timeout can end a read.
func TestALockedKeywordFillTableEndsItsReadAtTheServerAndTheBootGoesOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that holds the lock: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table public.search_text_versions_fill in access exclusive mode`); err != nil {
		t.Fatalf("lock search_text_versions_fill: %v", err)
	}
	const fields = `search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error=ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)`

	if got := deferralFields(searchFillTableRows(testwait.Context(t), database.Pool, clocktest.New(time.Now()), quickSearchFill)); got != fields {
		t.Errorf("under the lock, the deferral's fields are\n  %s\nwant\n  %s", got, fields)
	}
	requireTheServerEndsTheRead(t, database, "search_text_versions_fill", "55P03", "lock timeout", quickSearchFill)
	requireNoKeywordFillCursorLockWait(t, database, "after the reads returned")

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: quickSearchFillEnv})
	process.waitHealthy(t)
	awaitRegistryAdmission(t, database, process)
	want := keywordFillDeferredLine + ` search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error="ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)"`
	if lines := process.logLines(keywordFillDeferredLine); len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Fatalf("the process logged the deferral %d times; want once, holding\n  %s\nin:\n%s", len(lines), want, process.Output.String())
	}
	requireNoKeywordFillCursorLockWait(t, database, "after the booted process logged the deferral")
}

// A read of a table the keyword fill writes that runs on with no lock to wait for is ended by
// Postgres's statement timeout, and the boot goes on. search_text_versions_fill is replaced with a
// view whose select sleeps 30 s, past the client's deadline. searchFillTableRows then gives that
// table unknown with Postgres's own statement timeout (57014) and the keyword table still none,
// and a read of that table alone ends with 57014 under a statement timeout shorter than the
// client's deadline. A process booted with DISPATCH_SEARCH_FILL=off on that database logs the same
// fields once, then serves: it answers its health check and the registry of live server processes
// admits it. Every read here, the process's included, runs at quickSearchFill's lock and statement
// timeouts. The client's deadline of each read here is on a fake clock the row never moves, and
// the process's is staged past the run (DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT), so only
// Postgres's own timeout can end a read.
func TestASlowKeywordFillTableReadEndsAtTheServerAndTheBootGoesOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`drop table public.search_text_versions_fill`,
		`create view public.search_text_versions_fill as select 1 as id from pg_sleep(30)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const fields = `search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error=ERROR: canceling statement due to statement timeout (SQLSTATE 57014)`
	if got := deferralFields(searchFillTableRows(testwait.Context(t), database.Pool, clocktest.New(time.Now()), quickSearchFill)); got != fields {
		t.Errorf("with a read that runs on, the deferral's fields are\n  %s\nwant\n  %s", got, fields)
	}
	requireTheServerEndsTheRead(t, database, "search_text_versions_fill", "57014", "statement timeout", quickSearchFill)

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: quickSearchFillEnv})
	process.waitHealthy(t)
	awaitRegistryAdmission(t, database, process)
	want := keywordFillDeferredLine + ` search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error="ERROR: canceling statement due to statement timeout (SQLSTATE 57014)"`
	if lines := process.logLines(keywordFillDeferredLine); len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Fatalf("the process logged the deferral %d times; want once, holding\n  %s\nin:\n%s", len(lines), want, process.Output.String())
	}
}

// requireTheServerEndsTheRead reads table alone at bounds, as searchFillTableRows reads each table,
// on a store of the database's own that traces the read (readBounds), and fails the test unless
// Postgres itself ends the read. The client's deadline is on a fake clock the row never moves, so
// nothing but the server or the shared wait's end (testwait.Context) can end the read here; two
// facts say that the server's bound comes first wherever the client's deadline runs. The setting of
// that timeout (lock_timeout, statement_timeout) the read runs under, read in the read's own session
// as the read begins, is set and shorter than bounds' client deadline. And the read ends with an
// error of the SQLSTATE code whose message cancels the statement due to that timeout (lock timeout,
// statement timeout): a cancel from the client is one Postgres reports as due to user request, or
// the context's own error, and fails it.
func requireTheServerEndsTheRead(t *testing.T, database *store.Store, table, code, timeout string, bounds searchFillReadBounds) {
	t.Helper()
	traced := &readBounds{read: "select exists(select 1 from public." + table + ")", setting: strings.ReplaceAll(timeout, " ", "_")}
	_, err := searchFillTableHoldsRow(testwait.Context(t), storetest.TracedStore(t, database, traced).Pool, clocktest.New(time.Now()), table, bounds)
	switch {
	case !traced.seen:
		t.Errorf("the read of %s never sent %q; want the read searchFillTableHoldsRow sends", table, traced.read)
	case traced.err != nil:
		t.Errorf("read %s in the session of the read of %s: %v", traced.setting, table, traced.err)
	case traced.bound <= 0 || traced.bound >= bounds.client:
		t.Errorf("the read of %s ran under %s = %q; want a bound above 0 and shorter than the client's deadline, %v, so that the server ends the read first",
			table, traced.setting, traced.value, bounds.client)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code || !strings.Contains(pgErr.Message, "due to "+timeout) {
		t.Errorf("the read of %s ended with %v; want Postgres's own error %s, canceling the statement due to %s", table, err, code, timeout)
	}
}

// readBounds is a query tracer (storetest.TracedStore) that, as the statement read begins, reads
// the setting it names in that statement's own session, on its connection and inside its
// transaction: current_setting's text in value, and as a duration in bound. seen says the read
// began, and err is the error of the setting's read. The tracer runs on the goroutine that sends
// the statement.
type readBounds struct {
	read, setting string
	seen          bool
	value         string
	bound         time.Duration
	err           error
}

func (b *readBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if b.seen || data.SQL != b.read {
		return ctx
	}
	b.seen = true
	var seconds float64
	b.err = conn.QueryRow(ctx, `select current_setting($1), extract(epoch from current_setting($1)::interval)::float8`, b.setting).Scan(&b.value, &seconds)
	b.bound = time.Duration(seconds * float64(time.Second))
	return ctx
}

func (b *readBounds) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// requireNoKeywordFillCursorLockWait fails the test when a backend of the database waits for a
// lock on search_text_versions_fill. when says at which moment the test reads it.
func requireNoKeywordFillCursorLockWait(t *testing.T, database *store.Store, when string) {
	t.Helper()
	var waiting int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks
		 where database = (select oid from pg_database where datname = current_database())
		   and relation = 'public.search_text_versions_fill'::regclass
		   and not granted`).Scan(&waiting); err != nil {
		t.Fatalf("read the lock waits on search_text_versions_fill: %v", err)
	}
	if waiting != 0 {
		t.Fatalf("%s, %d backends still wait for a lock on search_text_versions_fill; want none", when, waiting)
	}
}

// deferralFields writes the fields searchFillTableRows answers as `key=value` pairs, one space
// between, in their order.
func deferralFields(fields []any) string {
	pairs := make([]string, 0, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		pairs = append(pairs, fmt.Sprintf("%v=%v", fields[i], fields[i+1]))
	}
	return strings.Join(pairs, " ")
}

// awaitRegistryAdmission waits, through the shared wait, for the registry of live server processes
// to hold a row, which on a database no other process serves is the process's own: once it is
// admitted, the process serves, and a keyword fill it started takes its hold.
func awaitRegistryAdmission(t *testing.T, database *store.Store, process *dispatchProcess) {
	t.Helper()
	testwait.Until(t, "the registry of live server processes to admit the process", func() (fmt.Stringer, bool) {
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_processes`).Scan(&rows); err != nil {
			t.Fatalf("read the registry of live server processes: %v", err)
		}
		return process.Output, rows > 0
	})
}
