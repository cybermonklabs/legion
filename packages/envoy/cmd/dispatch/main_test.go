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
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads/githubreadstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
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

func TestResolveBootConfigRunsAllWithNoRolesAndRefusesAnUnknownWord(t *testing.T) {
	t.Parallel()
	unset := resolveWith(t, nil)
	all := resolveWith(t, map[string]string{"DISPATCH_ROLES": "all"})
	if unset.Roles != roles.All || !reflect.DeepEqual(unset, all) {
		t.Errorf("unset roles = %v, explicit all = %v, want identical boot configs with all roles", unset.Roles, all.Roles)
	}
	if boot := resolveWith(t, map[string]string{"DISPATCH_ROLES": "api,rooms"}); boot.Roles != roles.Of(roles.API, roles.Rooms) {
		t.Errorf("DISPATCH_ROLES=api,rooms: roles = %v", boot.Roles)
	}
	refusedWith(t, map[string]string{"DISPATCH_ROLES": "web"}, `DISPATCH_ROLES: unknown role "web"`)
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

const testIAPAudience = "/projects/123456789012/global/backendServices/9876543210"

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
	giveUpOIDCAt(&boot, clock.DeadlineAt(testwait.GiveUpAt(t)))
	return boot
}

func iapAssertion(t *testing.T, keys *oidctest.Issuer, key *oidctest.Key, audience, hd string) string {
	t.Helper()
	now := time.Now()
	return keys.Mint(t, key, map[string]any{
		"iss": oidc.IAPIssuer, "aud": audience, "sub": "accounts.google.com:118000000000000000001",
		"email": "A.Person@" + hd, "hd": hd, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(),
	})
}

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

func TestResolveBootConfigRefusesAPartialSignIn(t *testing.T) {
	t.Parallel()
	_, err := resolveBootConfig(envGetter(signInEnvironment(map[string]string{"DISPATCH_SIGNIN_GROUP": ""})))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_GROUP") || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_DOMAIN") {
		t.Fatalf("sign-in with neither group nor domain: error = %v, want both missing options named", err)
	}
}

func TestResolveBootConfigRefusesSignInSettingsItCannotUse(t *testing.T) {
	t.Parallel()
	noSignIn := map[string]string{"DATABASE_URL": "postgres://dispatch", "DISPATCH_AGENT_TOKEN": "agent-token"}
	issuerUserinfo := "madeUpIssuerUser0123:madeUpIssuerSecret0123" + "@"
	const queryToken = "madeUpQueryToken0123456789"
	const schemelessIssuer = "accounts.google.com"
	const pathTokenTail = "adeUpPathToken0123456789"
	const encodedPathIssuer = "https://issuer.example/%6D" + pathTokenTail
	with := func(base, overrides map[string]string) map[string]string {
		values := maps.Clone(base)
		maps.Copy(values, overrides)
		return values
	}
	for _, tc := range []struct {
		name  string
		env   map[string]string
		names []string
	}{
		{"both a group and a domain", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}),
			[]string{"DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_DOMAIN", "both set"}},
		{"both, with the secret missing too", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com", "DISPATCH_SIGNIN_CLIENT_SECRET": ""}),
			[]string{"DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_DOMAIN", "both set"}},
		{"a domain alone", with(noSignIn, map[string]string{"DISPATCH_SIGNIN_DOMAIN": "example.com"}),
			[]string{"DISPATCH_SIGNIN_ISSUER", "DISPATCH_SIGNIN_CLIENT_ID", "DISPATCH_SIGNIN_CLIENT_SECRET", "missing"}},
		{"a domain without its secret", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_CLIENT_SECRET": ""}),
			[]string{"DISPATCH_SIGNIN_CLIENT_SECRET", "missing"}},
		{"an issuer and a client with no secret, group or domain", with(noSignIn, map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com", "DISPATCH_SIGNIN_CLIENT_ID": "dispatch-client"}),
			[]string{"DISPATCH_SIGNIN_CLIENT_SECRET", "DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_DOMAIN", "missing"}},
		{"a domain under a Cognito pool", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/pool"}),
			[]string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_ISSUER", "https://accounts.google.com"}},
		{"a domain under Google's schemeless issuer", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": schemelessIssuer}),
			[]string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_ISSUER", "https://accounts.google.com"}},
		{"a domain under an issuer with an encoded token in its path", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": encodedPathIssuer}),
			[]string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_ISSUER", "https://accounts.google.com"}},
		{"a malformed domain under another issuer", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/pool", "DISPATCH_SIGNIN_DOMAIN": "Example.com"}),
			[]string{"DISPATCH_SIGNIN_DOMAIN", "DISPATCH_SIGNIN_ISSUER", "https://accounts.google.com"}},
		{"a group under Google's issuer", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com"}),
			[]string{"DISPATCH_SIGNIN_GROUP", "DISPATCH_SIGNIN_DOMAIN", "https://accounts.google.com"}},
		{"a sign-in issuer holding a credential", signInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://" + issuerUserinfo + "issuer.example/pool"}),
			[]string{"DISPATCH_SIGNIN_ISSUER", "password"}},
		{"a service-token issuer holding a credential", with(noSignIn, map[string]string{"DISPATCH_OIDC_ISSUER": "https://" + issuerUserinfo + "oidc.example/id/CLUSTER", "DISPATCH_OIDC_AUDIENCE": "dispatch"}),
			[]string{"DISPATCH_OIDC_ISSUER", "password"}},
		{"a sign-in issuer with a token in its query", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/?token=" + queryToken}),
			[]string{"DISPATCH_SIGNIN_ISSUER", "query"}},
		{"a sign-in issuer with a token in its fragment", googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_ISSUER": "https://issuer.example/#" + queryToken}),
			[]string{"DISPATCH_SIGNIN_ISSUER", "fragment"}},
		{"a service-token issuer with a token in its query", with(noSignIn, map[string]string{"DISPATCH_OIDC_ISSUER": "https://oidc.example/id/CLUSTER?token=" + queryToken, "DISPATCH_OIDC_AUDIENCE": "dispatch"}),
			[]string{"DISPATCH_OIDC_ISSUER", "query"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveBootConfig(envGetter(tc.env))
			if err == nil {
				t.Fatal("boot accepted the invalid settings")
			}
			for _, name := range tc.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("error %q does not identify %q", err, name)
				}
			}
			for _, private := range []string{"madeUpIssuerUser0123", "madeUpIssuerSecret0123", pathTokenTail, queryToken, "client-secret"} {
				if strings.Contains(err.Error(), private) {
					t.Error("boot refusal disclosed an issuer or client credential")
				}
			}
		})
	}
	for _, domain := range []string{"Example.com", "example", "exa_mple.com", "https://example.com", "alice@example.com", "-example.com", "example-.com", "example..com", ".example.com", "example.com.", "ex ample.com", strings.Repeat("a", 64) + ".com", strings.Repeat(strings.Repeat("a", 63)+".", 4) + "com"} {
		_, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain})))
		if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_DOMAIN") || !strings.Contains(err.Error(), "lowercase domain") {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: err = %v, want a domain syntax refusal", domain, err)
		}
	}
	for _, domain := range []string{"example.com", "d.example", "eng.example.co.uk", "x-1.example", strings.Repeat("a", 63) + ".com"} {
		if _, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_DOMAIN": domain}))); err != nil {
			t.Errorf("DISPATCH_SIGNIN_DOMAIN=%q: %v, want accepted", domain, err)
		}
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
	_, err = resolveBootConfig(devSignInEnvironment(map[string]string{
		"DISPATCH_SIGNIN_ISSUER": "https://accounts.google.com", "DISPATCH_SIGNIN_CLIENT_ID": "c",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "s", "DISPATCH_SIGNIN_DOMAIN": "example.com",
	}))
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_SIGNIN_* must be unset") {
		t.Fatalf("dev sign-in with the domain sign-in settings: err = %v, want the fence's refusal", err)
	}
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
	if boot.AgentSecretsTokenFile != "/var/run/secrets/broker/token" {
		t.Fatalf("AgentSecretsTokenFile = %q, want the trimmed path", boot.AgentSecretsTokenFile)
	}
}

func TestResolveBootConfigRejectsAgentSecretsURLWithPathOrBadScheme(t *testing.T) {
	t.Parallel()
	base := map[string]string{
		"DATABASE_URL":                              "postgres://dispatch",
		"DISPATCH_AGENT_TOKEN":                      "agent-token",
		"DISPATCH_IDENTITY":                         "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "1",
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": "/var/run/secrets/broker/token",
	}
	for _, badURL := range []string{"broker.internal:9090", "https://broker.internal/v1", "http://LOCALHOST:9090"} {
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
	embedProblems := settingProblems{firstOnly: true}
	collectAzureEmbedder(envGetter(map[string]string{"DISPATCH_AZURE_EMBED_ENDPOINT": "embed:" + secret + at + "resource.openai.azure.com/models"}), &embedProblems)
	embedErr := embedProblems.first()
	chatProblems := settingProblems{firstOnly: true}
	resolveWritingSettings(envGetter(anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": "chat:" + secret + at + "chat.example/v1"})), &chatProblems)
	chatErr := chatProblems.first()
	for setting, err := range map[string]error{"ENVOY_URL=": envoyErr, "DISPATCH_AZURE_EMBED_ENDPOINT=": embedErr, commandBarModel + "ENDPOINT=": chatErr} {
		if err == nil || !strings.Contains(err.Error(), setting) {
			t.Errorf("the refusal = %v, want one naming %s", err, setting)
			continue
		}
		if strings.Contains(err.Error(), secret[:10]) {
			t.Errorf("the refusal %q holds part of the secret", err)
		}
	}
}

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
		commandBarModel + "ENDPOINT": func(value string) map[string]string {
			return signInEnvironment(anthropicGroup(commandBarModel, map[string]string{commandBarModel + "ENDPOINT": value}))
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
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{"INFRA"},
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	accountToken := writeFile(t, "account-token", "dispatchs-own-account-token")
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
		const deploys = "a-deploys-token-the-broker-issued"
		broker.Says(deploys, ciphertoken.Introspection{
			Active: true, Session: "example-deploys", Service: "example-org/example-repo/.github/workflows/deploy.yaml@refs/heads/main",
			ProjectScope: cipheroauth.ProjectScopeDeploys, Scope: cipheroauth.ScopeDeploys,
			ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: cipheroauth.ExchangeClientID, Thumbprint: caller.JKT(),
			ValidFor: new(int64(8)),
		})
		decided, err := verifier.Verify(t.Context(), caller.Signed(t, http.MethodGet, public+route, deploys))
		if err != nil || !decided.DeploysOnly {
			t.Errorf("the verifier main builds answered a deploys token %+v, %v; want a caller marked deploys-only", decided, err)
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
	if err != nil || boot.OIDCIssuers != nil || boot.OIDCAudience != "" {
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
	if err != nil || !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{URL: "https://oidc.example"}}) || boot.OIDCAudience != "dispatch" {
		t.Fatalf("both: boot=%#v err=%v", boot, err)
	}
}

func TestDispatchHandlerReportsDisabledNATS(t *testing.T) {
	t.Parallel()
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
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

func TestDispatchHandlerReportsDisconnectedNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: &envoybustest.Client{}, presence: newStreamPresence(streamUnknown, nil)}, nil, nil, "", nil, nil, issuers{}, nil)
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

func TestHealthzNamesAMissingStream(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct {
		name     string
		presence *streamPresence
		want     string
	}{
		{"NATS disabled", nil, "null"},
		{"unknown", newStreamPresence(streamUnknown, nil), "null"},
		{"present", newStreamPresence(streamPresent, nil), "[]"},
		{"missing", newStreamPresence(streamMissing, nil), `["ENVOY_NOTIFICATIONS"]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var client *envoybustest.Client
			if row.presence != nil {
				client = &envoybustest.Client{}
			}
			for _, db := range []struct {
				store  *store.Store
				status int
				ok     string
			}{{database, http.StatusOK, "true"}, {nil, http.StatusServiceUnavailable, "false"}} {
				response := httptest.NewRecorder()
				handler := dispatchHandler(http.NewServeMux(), metrics.New(), db.store, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: client, presence: row.presence}, nil, nil, "", nil, nil, issuers{}, nil)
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

// If this test fails because it is brittle, delete it.
func TestTheStreamMetricFollowsPresence(t *testing.T) {
	t.Parallel()
	const family = "envoy_dispatch_nats_stream_missing"
	presence := newStreamPresence(streamUnknown, nil)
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

type untouchedFiles struct{ files.Store }

func TestDispatchHandlerLivezAnswersWithoutDependencies(t *testing.T) {
	t.Parallel()
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the router served %s %s", r.Method, r.URL.Path)
	})
	response := httptest.NewRecorder()
	dispatchHandler(router, metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if response.Code != http.StatusNoContent {
		t.Fatalf("GET /livez status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if response.Body.Len() != 0 {
		t.Fatalf("GET /livez body = %q, want none", response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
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
	dispatchHandler(router, registry, nil, nil, clock.Deadline{}, natsHealth{}, nil, untouchedFiles{}, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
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

func TestDispatchHandlerReportsTheFileStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probe := func(store files.Store) (int, map[string]any) {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, store, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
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

func TestDispatchHandlerReportsEachIssuersDiscovery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probe := func(configured issuers) (int, map[string]any) {
		t.Helper()
		response := httptest.NewRecorder()
		dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, configured, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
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
		serviceTokens: oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: serviceTokenIssuer.URL()}}, "dispatch", oidc.WithWaitArm(testwait.BoundArm(t))),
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

func TestHealthzReportsTheBuildCommitAndTheAppliedSchemaVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, commit, nil, nil, issuers{}, nil)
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

func TestHealthzReportsAnUnstampedCommitAsNull(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	want := map[string]any{
		"ok": false, "db": false, "nats": nil, "outbox_nats": nil, "outbox_inbox": nil, "outbox_inbox_refused": nil, "outbox_one_at_a_time": nil, "missing_streams": nil, "files": nil, "signin": nil, "service_tokens": nil, "github": nil,
		"commit": nil, "fleet_commit": nil, "schema_version": nil, "outbox_publisher": false, "idempotency_keys": true,
	}
	for field, value := range want {
		if got, found := health[field]; !found || got != value {
			t.Fatalf("healthz %s = %#v (present %t), want %#v", field, got, found, value)
		}
	}
	if len(health) != len(want) {
		t.Fatalf("healthz = %#v, want exactly the fields %v", health, want)
	}
	if response.Code != http.StatusServiceUnavailable {
		t.Errorf("healthz without a database returned %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
}

func TestHealthzNamesEachStateOfAGitHubReadFromItsCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	succeededAt := time.Date(2026, 11, 18, 3, 4, 5, 678901000, time.FixedZone("UTC+2", 2*60*60))
	failedAt := succeededAt.Add(90 * time.Second)
	cause := githubreads.Failure{Kind: githubreads.NoAnswer}.Public()
	recorded := loadedGitHubReadCopy(t, []githubreads.Recorded{
		{Read: githubreads.ArchitectureImport, At: succeededAt, Succeeded: true},
		{Read: githubreads.DeliveryReconcile, At: failedAt, Cause: cause},
		{Read: githubreads.CIReconcile, At: failedAt, Cause: "a read this process does not run"},
	})
	reads := &gitHubReads{recordCopy: recorded, runs: map[githubreads.Read]bool{
		githubreads.WebhookRedelivery:  true,
		githubreads.ArchitectureImport: true,
		githubreads.DeliveryReconcile:  true,
		githubreads.CIReconcile:        false,
	}}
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
	fromTheCopy := map[string]map[string]any{
		"webhook_redelivery":  entry("no_attempt", nil, nil),
		"architecture_import": entry("succeeded", &succeededAt, nil),
		"delivery_reconcile":  entry("failed", &failedAt, &cause),
		"ci_reconcile":        entry("off", nil, nil),
	}

	status, health := probeGitHubReads(t, database, reads)
	if status != http.StatusOK || !health.OK || !health.DB {
		t.Fatalf("healthz with a failed GitHub read = %d, ok %t, db %t; want 200 with ok and db true", status, health.OK, health.DB)
	}
	requireGitHubReads(t, "with the copy loaded", health.GitHub, fromTheCopy)

	status, health = probeGitHubReads(t, nil, reads)
	if status != http.StatusServiceUnavailable || health.OK || health.DB {
		t.Fatalf("healthz with no database = %d, ok %t, db %t; want 503 with ok and db false", status, health.OK, health.DB)
	}
	requireGitHubReads(t, "with no database", health.GitHub, fromTheCopy)

	unloaded := &gitHubReads{recordCopy: &githubreads.Copy{}, runs: reads.runs}
	_, health = probeGitHubReads(t, database, unloaded)
	requireGitHubReads(t, "before the copy has loaded", health.GitHub, map[string]map[string]any{
		"webhook_redelivery":  entry("unknown", nil, nil),
		"architecture_import": entry("unknown", nil, nil),
		"delivery_reconcile":  entry("unknown", nil, nil),
		"ci_reconcile":        entry("off", nil, nil),
	})
}

// TestHealthzNamesNothingOfAPrivateProjectWhereAGitHubReadFailed: each read's stored cause holds words that
// name an issue, as a server of an earlier release stores them. Anyone may read /healthz, so it answers
// that the read failed, and when, and none of those words.
func TestHealthzNamesNothingOfAPrivateProjectWhereAGitHubReadFailed(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2026, 12, 7, 3, 4, 5, 0, time.UTC)
	var rows []githubreads.Recorded
	runs, want := map[githubreads.Read]bool{}, map[string]map[string]any{}
	for _, read := range githubreadstest.Reads() {
		rows = append(rows, githubreads.Recorded{Read: read, At: failedAt, Cause: "read the Legion state of VAULT-1: status 503"})
		runs[read] = true
		want[string(read)] = map[string]any{"state": "failed", "at": failedAt.Format(time.RFC3339Nano), "cause": githubreads.Failure{}.Public()}
	}
	_, health := probeGitHubReads(t, storetest.Open(t), &gitHubReads{recordCopy: loadedGitHubReadCopy(t, rows), runs: runs})
	if strings.Contains(string(health.GitHub), "VAULT") {
		t.Errorf("healthz names VAULT's issue: %s", health.GitHub)
	}
	requireGitHubReads(t, "with the words of an earlier release stored", health.GitHub, want)
}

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

type gitHubReadsHealth struct {
	OK     bool            `json:"ok"`
	DB     bool            `json:"db"`
	GitHub json.RawMessage `json:"github"`
}

func probeGitHubReads(t *testing.T, database *store.Store, reads *gitHubReads) (int, gitHubReadsHealth) {
	t.Helper()
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, reads).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health gitHubReadsHealth
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health response %s: %v", response.Body.String(), err)
	}
	return response.Code, health
}

func requireGitHubReads(t *testing.T, when string, github json.RawMessage, want map[string]map[string]any) {
	t.Helper()
	var order []string
	for _, read := range githubreadstest.Reads() {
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

func TestHealthzReportsWhetherThisProcessPublishesTheOutbox(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	type process struct {
		outbox  *outbox.Outbox
		handler http.Handler
		stop    func()
	}
	start := func(database *store.Store, stoodBy func()) *process {
		t.Helper()
		client, err := envoybustest.Connect([]string{url})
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
		return &process{outbox: publisher, handler: dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: client, presence: newStreamPresence(streamUnknown, nil)}, publisher, nil, "", nil, nil, issuers{}, nil), stop: stop}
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
	testwait.Until(t, "healthz to report the standby publishing once the holder stops", func() (bool, bool) {
		publishing := probe(second)
		return publishing, publishing
	})
}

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
		dispatchHandler(http.NewServeMux(), metrics.New(), probe.database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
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

func TestHealthzAnswersWhileEveryPooledConnectionIsHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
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

	handler := dispatchHandler(http.NotFoundHandler(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.Code != http.StatusOK || health["ok"] != true || health["db"] != true {
		t.Fatalf("health probe = %d %#v, want 200 with ok and db true", response.Code, health)
	}
}

type unansweringBucket struct {
	*filestest.Memory
	clock   clock.Clock
	started chan struct{}
}

func (b unansweringBucket) Healthy(ctx context.Context) error {
	ctx, cancel := b.clock.WithTimeout(ctx, store.HealthProbeTimeout)
	defer cancel()
	close(b.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestHealthzBoundsColdOutages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		bucket bool
	}{
		{"Postgres only", false},
		{"Postgres and bucket", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			migrated := storetest.Open(t)
			dsn, err := url.Parse(migrated.Pool.Config().ConnString())
			if err != nil {
				t.Fatal("the test database URL does not parse")
			}
			var stopped atomic.Bool
			stalled := make(chan struct{}, 1)
			upstream := dsn.Host
			dsn.Host = listenPostgresProxy(t, func(client net.Conn) {
				if !stopped.Load() {
					proxyPostgresConnection(client, upstream, &stopped)
					return
				}
				defer client.Close()
				select {
				case stalled <- struct{}{}:
				default:
				}
				<-t.Context().Done()
			})
			db, err := store.Open(ctx, dsn.String())
			if err != nil {
				t.Fatalf("open database through proxy: %v", err)
			}
			t.Cleanup(db.Pool.Close)
			if _, err := db.Pool.Exec(ctx, "select 1"); err != nil {
				t.Fatalf("query through the proxy before the outage: %v", err)
			}

			fake := clocktest.New(time.Time{})
			bucketStarted := make(chan struct{})
			var bucket files.Store
			var wantFiles any
			if row.bucket {
				bucket = unansweringBucket{filestest.NewMemory(), fake, bucketStarted}
				wantFiles = false
			}
			handler := healthzHandler(db, fake, clock.Deadline{}, natsHealth{}, nil, bucket, "", nil, nil, issuers{}, nil)
			response := httptest.NewRecorder()
			done := make(chan struct{})
			stopped.Store(true)
			go func() {
				defer close(done)
				handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/healthz", nil))
			}()
			testwait.Receive(t, "a cold database probe blocked at the socket", stalled)
			if row.bucket {
				testwait.Receive(t, "the file probe started without waiting for Postgres", bucketStarted)
			}
			due := fake.Now().Add(store.HealthProbeTimeout)
			fake.AwaitArmedAt(t, "the probe deadline", due)
			fake.Set(due.Add(-time.Nanosecond))
			select {
			case <-done:
				t.Fatal("health answered while the configured probes were still waiting")
			default:
			}
			fake.Set(due)
			testwait.Receive(t, "health answer after the probe deadline", done)
			var health map[string]any
			if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
				t.Fatalf("decode health response: %v", err)
			}
			if response.Code != http.StatusServiceUnavailable || health["ok"] != false || health["db"] != false ||
				health["schema_version"] != nil || health["files"] != wantFiles {
				t.Fatalf("health probe = %d %#v, want 503 with db=false, no schema version, and files=%v", response.Code, health, wantFiles)
			}
		})
	}
}

func blackholePostgres(t *testing.T, upstream string, blackholed *atomic.Bool) string {
	t.Helper()
	return listenPostgresProxy(t, func(client net.Conn) {
		proxyPostgresConnection(client, upstream, blackholed)
	})
}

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

type slowPostgresDials struct {
	delayed     atomic.Int64
	undelayed   atomic.Int64
	sslRequests atomic.Int64
}

func slowPostgres(t *testing.T, upstream string, dialDelay time.Duration, delayEveryDial bool) (string, *slowPostgresDials) {
	t.Helper()
	dials := new(slowPostgresDials)
	address := listenPostgresProxy(t, func(client net.Conn) {
		slowPostgresConnection(client, upstream, dialDelay, delayEveryDial, dials)
	})
	return address, dials
}

const maxPostgresFirstMessage = 4 + 10_000

func slowPostgresConnection(client net.Conn, upstream string, dialDelay time.Duration, delayEveryDial bool, dials *slowPostgresDials) {
	defer client.Close()
	first := readPostgresFirstMessage(client)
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
	forwardPostgresStartup(client, upstream, first)
}

func readPostgresFirstMessage(client net.Conn) []byte {
	var length [4]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return nil
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 8 || size > maxPostgresFirstMessage {
		return nil
	}
	first := make([]byte, size)
	copy(first, length[:])
	if _, err := io.ReadFull(client, first[4:]); err != nil {
		return nil
	}
	return first
}

func forwardPostgresStartup(client net.Conn, upstream string, first []byte) {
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

type postgresFirstAction string

const (
	postgresForward   postgresFirstAction = "forward"
	postgresDelay     postgresFirstAction = "delay"
	postgresRejectSSL postgresFirstAction = "reject SSLRequest"
	postgresInvalid   postgresFirstAction = "invalid first message"
)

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

func proxyPostgresConnection(client net.Conn, upstream string, blackholed *atomic.Bool) {
	defer client.Close()
	holdWhileBlackholed(blackholed)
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

func holdWhileBlackholed(blackholed *atomic.Bool) {
	for blackholed.Load() {
		time.Sleep(20 * time.Millisecond)
	}
}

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
			holdWhileBlackholed(blackholed)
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

func envGetter(values map[string]string) settingValues {
	return readSettings(func(key string) (string, bool) {
		value, set := values[key]
		return value, set
	})
}

const memoryTestServeEnv = "DISPATCH_MEMORY_TEST_SERVE"

const fillLoadChildEnv = "DISPATCH_FILL_LOAD_CHILD_URL"

func runFillDatabaseLoad(address string) int {
	ctx := context.Background()
	var connections []*pgx.Conn
	defer func() {
		for _, conn := range connections {
			_ = conn.Close(ctx)
		}
	}()
	for range 10 {
		conn, err := pgx.Connect(ctx, address)
		if err != nil {
			fmt.Fprintln(os.Stderr, "connect the external database load:", err)
			return 1
		}
		connections = append(connections, conn)
		if _, err := conn.Exec(ctx, "begin"); err != nil {
			fmt.Fprintln(os.Stderr, "begin the external database load:", err)
			return 1
		}
	}
	fmt.Println("fill database load ready")
	var release [1]byte
	if _, err := os.Stdin.Read(release[:]); err != nil {
		fmt.Fprintln(os.Stderr, "read the external database load release:", err)
		return 1
	}
	return 0
}

const lazyTemplatesEnv = "DISPATCH_TEST_LAZY_TEMPLATES"

var dispatchTestParallelism = 8

var stopFailoverBroker func() error

var twoBuildCLIDir string

const serverTag = "testhooks"

func TestMain(m *testing.M) {
	if address := os.Getenv(fillLoadChildEnv); address != "" {
		os.Exit(runFillDatabaseLoad(address))
	}
	if os.Getenv(memoryTestServeEnv) == "1" {
		main()
		os.Exit(0)
	}
	if os.Getenv(iapFixtureServeEnv) == "1" {
		serveIAPFixture()
		os.Exit(0)
	}
	lazyTemplates, set := os.LookupEnv(lazyTemplatesEnv)
	if set && lazyTemplates != "1" && lazyTemplates != "filled" {
		fmt.Fprintf(os.Stderr, "%s=%q is invalid; set 1 or filled, or leave it unset\n", lazyTemplatesEnv, lazyTemplates)
		os.Exit(1)
	}
	eager, filled := !set, []storetest.Filled{restoreTemplate}
	if lazyTemplates == "filled" {
		eager, filled = true, nil
	}
	if dispatchTestParallelism > 0 {
		if err := flag.Set("test.parallel", strconv.Itoa(dispatchTestParallelism)); err != nil {
			panic("set this package's default -parallel: " + err.Error())
		}
	}
	flag.Parse()
	storetest.LetStoresSitIdle()
	os.Exit(cmdtest.Run(func() int {
		wait := startDispatchEarlyBuilds()
		code := mergewindowtest.Run(func() int {
			return storetest.RunProcesses(testlimits.MaxProcessesAtOnce, testlimits.FewestProcesses, func(processes int) int {
				dispatchSlots = newProcessSlots(processes)
				return testwait.Run(m)
			}, eager, filled...)
		})
		wait()
		if dir := newerBuildOverlay.dir; dir != "" {
			if err := os.RemoveAll(dir); err != nil {
				fmt.Fprintf(os.Stderr, "remove the newer build's overlay: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
		}
		if stopFailoverBroker != nil {
			if err := stopFailoverBroker(); err != nil {
				fmt.Fprintf(os.Stderr, "stop the failover drill's broker server and remove its directory: %v\n", err)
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

func dispatchCopy(t *testing.T) string {
	t.Helper()
	if err := dispatchCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func dispatchCopyRefusal() error {
	if os.Getenv(fillLoadChildEnv) != "" {
		return errors.New("a database-load copy cannot start another copy")
	}
	for _, marker := range []string{memoryTestServeEnv, iapFixtureServeEnv} {
		if os.Getenv(marker) == "1" {
			return fmt.Errorf("this process has %s=1, so it was started as a Dispatch server, but it runs the tests: this build of the tests has no TestMain that runs the server, and a copy started here would run the tests again", marker)
		}
	}
	return nil
}

func TestWriteBlockIDBackfillReportKeepsDocumentStatus(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		label, detail string
		report        docs.BlockIDBackfill
		success       bool
	}{
		{"skipped", "service stopping", docs.BlockIDBackfill{ArtifactID: "artifact-1", Skipped: "service stopping"}, true},
		{"error", "persist update", docs.BlockIDBackfill{ArtifactID: "artifact-2", Err: errors.New("persist update")}, false},
	} {
		t.Run(row.label, func(t *testing.T) {
			var out bytes.Buffer
			if got := writeBlockIDBackfillReport(&out, row.report); got != row.success {
				t.Errorf("report success = %t, want %t", got, row.success)
			}
			fields := strings.Fields(out.String())
			if len(fields) < 3 || fields[0] != row.report.ArtifactID || fields[1] != row.label || !strings.Contains(out.String(), row.detail) {
				t.Errorf("report = %q, want %s marked %s with reason %q", out.String(), row.report.ArtifactID, row.label, row.detail)
			}
		})
	}
}

func requireReportCounts(t *testing.T, output string, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, field := range strings.Fields(output) {
		name, raw, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		if _, expected := want[name]; !expected {
			continue
		}
		n, err := strconv.Atoi(raw)
		if _, duplicate := got[name]; err != nil || duplicate {
			t.Fatalf("invalid field %s in report %q", field, output)
		}
		got[name] = n
	}
	if !maps.Equal(got, want) {
		t.Errorf("report counts = %v, want %v", got, want)
	}
}

func TestWriteAnchorBlockBackfillReport(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	writeAnchorBlockBackfillReport(&output, docs.AnchorBlockBackfill{Comments: 3, Skipped: 1})
	requireReportCounts(t, output.String(), map[string]int{"comments": 3, "skipped": 1})
}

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
	requireReportCounts(t, output.String(), map[string]int{
		"documents": 4, "asks": 3, "comments": 2, "messages": 1, "orphans": 5, "edges": 9,
		"blocks_owed": 4, "items_owed": 6,
	})
}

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

	boot, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": "", "DISPATCH_LISTEN_HOST": "", "DISPATCH_PORT": "8799"}))
	if err != nil || boot.ListenAddr != ":8799" {
		t.Errorf("without the flag: ListenAddr = %q, %v; want \":8799\"", boot.ListenAddr, err)
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"DISPATCH_DEV_SIGNIN": "", "DISPATCH_PORT": "70000"})); err == nil || !strings.Contains(err.Error(), "DISPATCH_PORT") {
		t.Errorf("DISPATCH_PORT=70000: err = %v, want a refusal naming DISPATCH_PORT", err)
	}
}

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

func TestResolveBootConfigDevSignInRefusesARemoteEnvoyListener(t *testing.T) {
	t.Parallel()
	for _, listenerURL := range []string{"https://listener.example.com", "http://10.0.0.5:9020"} {
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": listenerURL})); err == nil || !strings.Contains(err.Error(), "ENVOY_URL") {
			t.Errorf("ENVOY_URL=%s: err = %v, want a refusal naming ENVOY_URL", listenerURL, err)
		}
	}
	for _, listenerURL := range []string{"", "http://127.0.0.1:9020", "http://localhost:9020", "http://[::1]:9020"} {
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": listenerURL})); err != nil {
			t.Errorf("ENVOY_URL=%q: %v, want a loopback listener accepted", listenerURL, err)
		}
	}
	if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_URL": "https://listener.example.com", "DISPATCH_DEV_SIGNIN": ""})); err != nil {
		t.Errorf("a remote listener without the flag: %v, want accepted", err)
	}
}

const devSignInOrigin = "http://127.0.0.1:8799"

func TestDevSignInRefusesAnAppKeyThatReachesGitHub(t *testing.T) {
	t.Parallel()
	withKey := &auth.AppConfig{ClientID: "Iv1.app", PEM: "app private key"}
	fromEnv := appCredentialSource{}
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
	for _, base := range []string{"http://127.0.0.1:9022", "http://localhost:9022", "http://[::1]:9022"} {
		if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_GITHUB_API_BASE": base}), devSignInOrigin, withKey, fromEnv); err != nil {
			t.Errorf("DISPATCH_GITHUB_API_BASE=%s: %v, want a loopback host accepted", base, err)
		}
	}
	for _, app := range []*auth.AppConfig{nil, {ClientID: "Iv1.app"}} {
		if err := devSignInLoadedFence(devSignInBoot(t, nil), devSignInOrigin, app, fromEnv); err != nil {
			t.Errorf("App %+v: %v, want accepted", app, err)
		}
	}
	if err := devSignInLoadedFence(devSignInBoot(t, map[string]string{"DISPATCH_DEV_SIGNIN": ""}), devSignInOrigin, withKey, fromEnv); err != nil {
		t.Errorf("an App key reaching GitHub without the flag: %v, want accepted", err)
	}
}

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

	_, throwaway := githubtest.Key(t)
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
	for _, port := range []string{"0", "70000", "18446744073709552616"} {
		if got, err := listenAddress(envGetter(map[string]string{"DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": port})); err == nil || !strings.Contains(err.Error(), "DISPATCH_PORT") {
			t.Errorf("port %q: listenAddress = %q, %v; want a refusal naming DISPATCH_PORT", port, got, err)
		}
	}
}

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

func addBackfillVersion(t *testing.T, database *store.Store, number int, content []byte, sha string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		select id, $1, $2, 'application/octet-stream', $3, $4 from artifacts where slug = 'notes-bin'
	`, number, content, len(content), sha); err != nil {
		t.Fatalf("seed version %d: %v", number, err)
	}
}

func rowHoldsBytes(t *testing.T, database *store.Store, number int) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `select content is not null from artifact_versions where number = $1`, number).Scan(&held); err != nil {
		t.Fatalf("read version %d: %v", number, err)
	}
	return held
}

func runBackfillFiles(t *testing.T, database *store.Store, bucket string, args ...string) (int, string) {
	t.Helper()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_FILE_STORE_BUCKET": bucket})
	var stdout, stderr bytes.Buffer
	code := runSubcommand(context.Background(), append([]string{"backfill-files"}, args...), env, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func runBackfillFilesWithS3(database *store.Store, fake *filestest.S3, bucket string, args ...string) (int, string) {
	openStore := func(_ context.Context, setting string) (files.Store, error) {
		return files.NewS3FromConfig(fake.Config(), setting), nil
	}
	var out bytes.Buffer
	code := backfillFiles(context.Background(), args, database.Pool.Config().ConnString(), bucket, openStore, &out)
	return code, out.String()
}

func TestTheBackfillFilesSubcommandPassesItsFlagsOn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		flags []string
		code  int
		needs []string
	}{
		{"one flag reaches configuration", []string{"--verify-only"}, 1, []string{"DISPATCH_FILE_STORE_BUCKET"}},
		{"conflicting flags rejected before configuration", []string{"--verify-only", "--restore"}, 2, []string{"--verify-only", "--restore"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := append([]string{"backfill-files"}, row.flags...)
			code := runSubcommand(t.Context(), args, envGetter(nil), &stdout, &stderr)
			if code != row.code {
				t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, row.code, stdout.String(), stderr.String())
			}
			for _, need := range row.needs {
				if !strings.Contains(stdout.String()+stderr.String(), need) {
					t.Errorf("%v: did not identify %s\n%s%s", args, need, stdout.String(), stderr.String())
				}
			}
		})
	}
}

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

	addBackfillVersion(t, database, 2, []byte("other bytes"), files.SHA256(body))
	addBackfillVersion(t, database, 3, []byte("sound bytes"), files.SHA256([]byte("sound bytes")))
	if code, out := runBackfillFilesWithS3(database, fake, bucket); code != 1 || !strings.Contains(out, "FAILED version") || !rowHoldsBytes(t, database, 2) || rowHoldsBytes(t, database, 3) {
		t.Fatalf("backfill-files over a row it cannot move: exit %d, corrupt row holds bytes %t, sound row holds bytes %t, want exit 1 with the corrupt row untouched and the sound row moved:\n%s", code, rowHoldsBytes(t, database, 2), rowHoldsBytes(t, database, 3), out)
	}
}

func TestBackfillFilesRefusesWhileAProcessWithoutABucketIsLive(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const bucket = "example-files-bucket"
	fake := filestest.NewS3Server(t, bucket)
	ctx := context.Background()
	seedBackfillFile(t, database)
	var bucketless, older string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable, file_store, owner_lock_protocol)
		values (gen_random_uuid(), 'bucketless0commit', '{fingerprint}', 1, 1, false, $1) returning instance::text`,
		store.OwnerLockProtocol).Scan(&bucketless); err != nil {
		t.Fatalf("add a bucketless server process: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'older0commit', '{fingerprint}', $1)
		returning instance::text`, store.OwnerLockProtocol).Scan(&older); err != nil {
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

func runKeywordVersionsRestore(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"keyword-versions-restore"}, env, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func TestKeywordVersionsRestoreWritesEachWholeVectorBack(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, restoreTemplate)
	parent := t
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
		const commit = "restore0commit"
		registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
			Commit: commit, SigningKeys: []string{"keyword-versions-restore-test-key"},
		}, nil)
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

	textversionstest.HoldSpecVectors(t, database)

	if !t.Run("with one spec vector gone it writes every other narrowed version in one transaction and names the rows it left", func(t *testing.T) {
		ctx := t.Context()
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
		for _, statement := range []string{
			`update artifact_versions set markdown = null where artifact_id = $1::uuid and number = $2`,
			`update artifact_versions set search = null where artifact_id = $1::uuid and number = $2`,
		} {
			if _, err := database.Pool.Exec(ctx, statement, artifact, number); err != nil {
				t.Fatalf("take away the vector of spec version %d of %s: %v", number, artifact, err)
			}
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
	pgErr := &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: `permission denied to create extension "vector"`}
	original := fmt.Errorf("apply migration 72: execute migration: migration 0072_embeddings_core.up.sql: %w", pgErr)
	explained := explainMigrateError(original)
	if !errors.Is(explained, original) {
		t.Fatalf("explainMigrateError does not wrap the original error (errors.Is fails)")
	}
	if !strings.Contains(explained.Error(), "deployment's bootstrap") {
		t.Errorf("explainMigrateError(%v) = %v, want it to name the deployment bootstrap", original, explained)
	}
}

func TestExplainMigrateErrorNamesTheDeploymentBootstrapOnAReadRolePermissionDenial(t *testing.T) {
	t.Parallel()
	pgErr := &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: "permission denied to create role",
		Detail: "Only roles with the CREATEROLE attribute may create roles."}
	original := fmt.Errorf("apply migration 20261224052013: execute migration: migration 20261224052013_dispatch_reader_columns.up.sql: %w", pgErr)
	explained := explainMigrateError(original)
	if !errors.Is(explained, original) {
		t.Fatalf("explainMigrateError does not wrap the original error (errors.Is fails)")
	}
	for _, want := range []string{"dispatch_reader", "dispatch_app", "dispatch_row_limited", "deployment's bootstrap"} {
		if !strings.Contains(explained.Error(), want) {
			t.Errorf("explainMigrateError(%v) = %v, want it to name %s", original, explained, want)
		}
	}
}

func TestExplainMigrateErrorNamesTheOwnersRightsOnADatabaseOwnerDenial(t *testing.T) {
	t.Parallel()
	pgErr := &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: "must be owner of database dispatch"}
	original := fmt.Errorf("apply migration 20261230125920: execute migration: migration 20261230125920_one_process_maintenance.up.sql: %w", pgErr)
	explained := explainMigrateError(original)
	if !errors.Is(explained, original) {
		t.Fatalf("explainMigrateError does not wrap the original error (errors.Is fails)")
	}
	for _, want := range []string{"ALTER DATABASE", "owner's role with INHERIT", "not something retrying the migration fixes"} {
		if !strings.Contains(explained.Error(), want) {
			t.Errorf("explainMigrateError(%v) = %v, want it to name %s", original, explained, want)
		}
	}
}

func TestExplainMigrateErrorPassesThroughAnUnrelatedMigrationFailure(t *testing.T) {
	t.Parallel()
	cases := map[string]error{
		"a different SQLSTATE entirely": fmt.Errorf(
			"apply migration 42: execute migration: migration 0042_something.up.sql: %w",
			&pgconn.PgError{Code: pgerrcode.UndefinedTable, Message: `relation "widgets" does not exist`},
		),
		"insufficient privilege but not about the vector extension": fmt.Errorf(
			"apply migration 43: execute migration: migration 0043_other.up.sql: %w",
			&pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: `permission denied for table widgets`},
		),
		"must be owner of another kind of object": fmt.Errorf(
			"apply migration 46: execute migration: migration 0046_other.up.sql: %w",
			&pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: `must be owner of table widgets`},
		),
		pgerrcode.FeatureNotSupported + " about another extension": fmt.Errorf(
			"apply migration 44: execute migration: migration 0044_other.up.sql: %w",
			&pgconn.PgError{Code: pgerrcode.FeatureNotSupported, Message: `extension "widgets" is not available`},
		),
		pgerrcode.RaiseException + " raised by another statement": fmt.Errorf(
			"apply migration 45: execute migration: migration 0045_other.up.sql: %w",
			&pgconn.PgError{Code: pgerrcode.RaiseException, Message: `a widget must have a name`},
		),
		"no PgError in the chain at all": errors.New(
			`apply migration 72: execute migration: migration 0072_embeddings_core.up.sql: ERROR: permission denied to create extension "vector"`,
		),
		"query canceled, regardless of caller": fmt.Errorf("migration: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled}),
		"context canceled":                     fmt.Errorf("migration: %w", context.Canceled),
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

var (
	keywordFillTookLine     = logLine("dispatch: the keyword fill took its hold; this process fills the keyword table")
	keywordFillStandbyLine  = logLine("dispatch: another process holds the keyword fill's hold; standing by")
	keywordFillDeferredLine = logLine("dispatch: the keyword fill is deferred; this process fills no keyword table", "setting", "DISPATCH_SEARCH_FILL", "value", "off")
)

const quickProcessHeartbeat = time.Second

// If this test fails because it is brittle, delete it.
func TestAProcessTheRegistryRefusesWritesNoKeywordVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writeKeywordFillComments(t, database, 200)
	owesBM25Counts(t, database)
	process, _ := startProcessTheRegistryRefuses(t, database)
	awaitTheRefusedProcessGivesUp(t, process, func(when string) {
		requireNoKeywordFillWrite(t, database, when)
		requireNoBM25CountsFillWrite(t, database, when)
	})

	requireNoKeywordFillWrite(t, database, "after the refused process exited")
	requireNoBM25CountsFillWrite(t, database, "after the refused process exited")
	for _, line := range []lineWant{keywordFillTookLine, keywordFillStandbyLine, bm25CountsFillBeganLine, logLineStarting("dispatch embedqueue: search coverage ")} {
		if process.loggedLine(line) {
			t.Fatalf("the refused process logged %s; want a keyword fill, a BM25 counts fill and a search coverage report that never started:\n%s", line, process.Output.String())
		}
	}
	var rounds int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from duty_passes where starts_with(lease, $1)`, embedqueue.ReportLease).Scan(&rounds); err != nil || rounds != 0 {
		t.Fatalf("duty_passes holds %d rounds of the search coverage report that the refused process took (%v), want none", rounds, err)
	}
}

const outboxHoldName = "dispatch-outbox"

var outboxHoldTookLine = logLine("dispatch outbox: took the publisher hold")

func TestAProcessTheRegistryRefusesTakesNoPublisherHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	refused, peer := startProcessTheRegistryRefuses(t, database)
	awaitTheRefusedProcessGivesUp(t, refused, func(when string) {
		requireNoOutboxHold(t, database, refused, when)
	})
	requireNoOutboxHold(t, database, refused, "after the refused process exited")

	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, peer); err != nil {
		t.Fatalf("remove the live peer: %v", err)
	}
	admitted := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{})
	admitted.waitHealthy(t)
	awaitRegistryAdmission(t, database, admitted)
	admitted.waitForLoggedLine(t, 30*time.Second, outboxHoldTookLine)
	if holds := outboxHoldRows(t, database); holds != 1 {
		t.Fatalf("the admitted process logged that it took the publisher hold, and duty_holds holds %d rows of %s; want 1:\n%s", holds, outboxHoldName, admitted.Output.String())
	}
}

func startProcessTheRegistryRefuses(t *testing.T, database *store.Store) (*dispatchProcess, string) {
	t.Helper()
	var peer string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'peer0commit', '{a-fingerprint-this-process-does-not-hold}', now() + interval '1 hour', $1)
		returning instance::text`,
		store.OwnerLockProtocol).Scan(&peer); err != nil {
		t.Fatalf("add a live peer that does not share the keys of the process: %v", err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		SigningKey: "a-key-the-peer-does-not-share",
		Env:        map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickProcessHeartbeat.String()},
	})
	process.waitForLoggedLine(t, 30*time.Second, registryRefusalLine)
	return process, peer
}

func awaitTheRefusedProcessGivesUp(t *testing.T, process *dispatchProcess, during func(when string)) {
	t.Helper()
	observed := time.Now()
	liveWindow := 3 * quickProcessHeartbeat
	wait := liveWindow + quickProcessHeartbeat
	testwait.UntilPolling(t, 250*time.Millisecond, "the refused process to exit after its first refusal", func() (withOutput[time.Duration], bool) {
		since := time.Since(observed)
		during(fmt.Sprintf("%v into the wait for admission", since.Round(time.Millisecond)))
		exited := false
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		return readWith(since, process.Output), exited
	})
	gaveUpLine := logLine("dispatch: register this server process").holding("error", "signing key set does not match a live server process")
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.loggedLine(gaveUpLine) {
		t.Fatalf("the refused process exited %d; want 1, with the refusal of the registry logged:\n%s", code, process.Output.String())
	}
	gaveUpAt := process.loggedLineAt(t, gaveUpLine)
	if waited := gaveUpAt.Sub(process.loggedLineAt(t, registryRefusalLine)); waited < liveWindow {
		t.Fatalf("the refused process gave up %v after its first refusal; the wait is a live window and a heartbeat, %v, and the test needs at least the window, %v:\n%s",
			waited.Round(time.Millisecond), wait, liveWindow, process.Output.String())
	}
}

func requireNoOutboxHold(t *testing.T, database *store.Store, process *dispatchProcess, when string) {
	t.Helper()
	if holds, logged := outboxHoldRows(t, database), process.loggedLine(outboxHoldTookLine); holds != 0 || logged {
		t.Fatalf("%s, duty_holds holds %d rows of %s and the process logged that it took the hold: %v; want neither:\n%s",
			when, holds, outboxHoldName, logged, process.Output.String())
	}
}

func outboxHoldRows(t *testing.T, database *store.Store) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from duty_holds where name = $1`, outboxHoldName).Scan(&rows); err != nil {
		t.Fatalf("read the rows of the outbox's publisher hold: %v", err)
	}
	return rows
}

func requireNoKeywordFillWrite(t *testing.T, database *store.Store, when string) {
	t.Helper()
	if writes := readKeywordFillWrites(t, database); writes != (keywordFillWrites{}) {
		t.Fatalf("%s, the keyword fill has %d holds, %d rows and %d cursor rows; want none of each", when, writes.holds, writes.rows, writes.cursors)
	}
}

type keywordFillWrites struct{ holds, rows, cursors int }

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

var bm25CountsFillBeganLine = logLine("dispatch: BM25 count fill began")

const bm25OwedItem = "registry-refused-long-comment"

func owesBM25Counts(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"write a long comment search item", `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('comment', $1, now(), 'comment', $1, repeat('The signing keys rotate on Monday. ', 200), ''::tsvector)`, []any{bm25OwedItem}},
		{"delete the counts its trigger wrote", `delete from search_items_bm25_terms where kind = 'comment' and id = $1`, []any{bm25OwedItem}},
		{"reopen the BM25 counts fill", `update search_items_bm25_terms_fill set kind = '', id = '', done = false, force = false, completed_at = null`, nil},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.what, err)
		}
	}
}

func requireNoBM25CountsFillWrite(t *testing.T, database *store.Store, when string) {
	t.Helper()
	var kind, id string
	var done, counted bool
	if err := database.Pool.QueryRow(context.Background(), `
		select f.kind, f.id, f.done,
		       exists (select from search_items_bm25_terms c where c.kind = 'comment' and c.id = $1)
		  from search_items_bm25_terms_fill f`, bm25OwedItem).Scan(&kind, &id, &done, &counted); err != nil {
		t.Fatalf("read the BM25 counts fill's record and the owed item's counts: %v", err)
	}
	if kind != "" || id != "" || done || counted {
		t.Fatalf("%s, the BM25 counts fill's record is at (%q, %q) with done %t, and the owed item has counts: %t; want the record at its first key, not done, and no counts",
			when, kind, id, done, counted)
	}
}

func writeKeywordFillComments(t *testing.T, database *store.Store, count int) []int64 {
	t.Helper()
	broker := events.NewBroker()
	issue := textversionstest.Issue
	ids := make([]int64, 0, count)
	for written := 0; written < count; {
		inThisOne := min(count-written, 500)
		comments := make([]model.Event, 0, inThisOne)
		for n := range inThisOne {
			body := fmt.Sprintf("The signing keys of region %d rotate on Monday.", written+n)
			comments = append(comments, textversionstest.PostEvent(issue, "comment.created", uuid.NewString(), body, false))
		}
		ids = append(ids, textversionstest.CommitEvents(t, database, broker, comments...)...)
		written += inThisOne
	}
	return ids
}

const keywordFillTablesEmpty = "search_text_versions_rows=none search_text_versions_fill_rows=none"

// If this test fails because it is brittle, delete it.
func TestDispatchSearchFillDecidesWhetherTheKeywordFillStarts(t *testing.T) {
	t.Parallel()
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		writeKeywordFillComments(t, database, 50)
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
		process.awaitLinesQueuedSoFar(t)
		if lines := process.linesMatching(keywordFillDeferredLine); len(lines) != 1 {
			t.Fatalf("the process logged the deferral %d times; want once:\n%s", len(lines), process.Output.String())
		}
		if !process.loggedLine(keywordFillDeferredLine.with("search_text_versions_rows", "none", "search_text_versions_fill_rows", "none")) {
			t.Fatalf("the deferral does not say %s, though neither table holds a row:\n%s", keywordFillTablesEmpty, process.Output.String())
		}
		for _, line := range []lineWant{keywordFillTookLine, keywordFillStandbyLine} {
			if process.loggedLine(line) {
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
		process.awaitLoggedLine(t, keywordFillTookLine)
		after := writeKeywordFillComments(t, database, 50)
		textversionstest.AwaitRowsUntil(t, database, append(before, after...), nil)
		if writes := readKeywordFillWrites(t, database); writes.holds == 0 || writes.rows == 0 || writes.cursors == 0 {
			t.Fatalf("the fill wrote every event's row, and the read counts %d holds, %d rows and %d cursor rows; want each above 0", writes.holds, writes.rows, writes.cursors)
		}
		process.awaitLinesQueuedSoFar(t)
		if process.loggedLine(keywordFillDeferredLine) {
			t.Fatalf("the process logged the deferral with DISPATCH_SEARCH_FILL=on:\n%s", process.Output.String())
		}
	})
}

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
			`search_text_versions_rows=unknown search_text_versions_rows_error=ERROR: relation "public.search_text_versions" does not exist (SQLSTATE ` + pgerrcode.UndefinedTable + `) search_text_versions_fill_rows=some`},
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
	want := keywordFillDeferredLine.with("search_text_versions_rows", "unknown",
		"search_text_versions_rows_error", `ERROR: relation "public.search_text_versions" does not exist (SQLSTATE `+pgerrcode.UndefinedTable+`)`,
		"search_text_versions_fill_rows", "some")
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(keywordFillDeferredLine); len(lines) != 1 || !want.holds(lines[0]) {
		t.Fatalf("the process logged the deferral %d times; want once, as %s, in:\n%s", len(lines), want, process.Output.String())
	}
}

const quickSearchFillLockTimeout = 500 * time.Millisecond

var quickSearchFill = searchFillBounds(quickSearchFillLockTimeout)

var quickSearchFillEnv = map[string]string{
	"DISPATCH_SEARCH_FILL":                   "off",
	"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT": quickSearchFillLockTimeout.String(),
	"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT": stagedPastTheRun.String(),
}

func TestALockedKeywordFillTableEndsItsReadAtTheServerAndTheBootGoesOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	lockKeywordFillCursorTable(t, database)
	const fields = `search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error=ERROR: canceling statement due to lock timeout (SQLSTATE ` + pgerrcode.LockNotAvailable + `)`

	if got := deferralFields(searchFillTableRows(testwait.Context(t), database.Pool, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)), quickSearchFill)); got != fields {
		t.Errorf("under the lock, the deferral's fields are\n  %s\nwant\n  %s", got, fields)
	}
	requireTheServerEndsTheRead(t, benchtime.EveryRun, database, "search_text_versions_fill", pgerrcode.LockNotAvailable, "lock timeout", quickSearchFill)
	requireNoKeywordFillCursorLockWait(t, database, "after the reads returned")

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: quickSearchFillEnv})
	process.waitHealthy(t)
	awaitRegistryAdmission(t, database, process)
	want := keywordFillDeferredLine.with("search_text_versions_rows", "none", "search_text_versions_fill_rows", "unknown",
		"search_text_versions_fill_rows_error", "ERROR: canceling statement due to lock timeout (SQLSTATE "+pgerrcode.LockNotAvailable+")")
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(keywordFillDeferredLine); len(lines) != 1 || !want.holds(lines[0]) {
		t.Fatalf("the process logged the deferral %d times; want once, as %s, in:\n%s", len(lines), want, process.Output.String())
	}
	requireNoKeywordFillCursorLockWait(t, database, "after the booted process logged the deferral")
}

func TestASlowKeywordFillTableReadEndsAtTheServerAndTheBootGoesOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	slowKeywordFillCursorTable(t, database)
	const fields = `search_text_versions_rows=none search_text_versions_fill_rows=unknown search_text_versions_fill_rows_error=ERROR: canceling statement due to statement timeout (SQLSTATE ` + pgerrcode.QueryCanceled + `)`
	if got := deferralFields(searchFillTableRows(testwait.Context(t), database.Pool, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)), quickSearchFill)); got != fields {
		t.Errorf("with a read that runs on, the deferral's fields are\n  %s\nwant\n  %s", got, fields)
	}
	requireTheServerEndsTheRead(t, benchtime.EveryRun, database, "search_text_versions_fill", pgerrcode.QueryCanceled, "statement timeout", quickSearchFill)

	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: quickSearchFillEnv})
	process.waitHealthy(t)
	awaitRegistryAdmission(t, database, process)
	want := keywordFillDeferredLine.with("search_text_versions_rows", "none", "search_text_versions_fill_rows", "unknown",
		"search_text_versions_fill_rows_error", "ERROR: canceling statement due to statement timeout (SQLSTATE "+pgerrcode.QueryCanceled+")")
	process.awaitLinesQueuedSoFar(t)
	if lines := process.linesMatching(keywordFillDeferredLine); len(lines) != 1 || !want.holds(lines[0]) {
		t.Fatalf("the process logged the deferral %d times; want once, as %s, in:\n%s", len(lines), want, process.Output.String())
	}
}

//nolint:paralleltest // it holds each read's time on the machine's clock to the client's deadline, which the load of the package's parallel tests could push past.
func TestAKeywordFillTableReadEndsBeforeTheClientsDeadlineOnTheClock(t *testing.T) {
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), keywordFillTableReadsAtADeploymentsBounds)
}

func keywordFillTableReadsAtADeploymentsBounds(t *testing.T, lane benchtime.Lane) {
	for _, row := range []struct {
		name, code, timeout string
		prepare             func(t *testing.T, database *store.Store)
	}{
		{"a locked cursor table", pgerrcode.LockNotAvailable, "lock timeout", lockKeywordFillCursorTable},
		{"a cursor table read that runs on", pgerrcode.QueryCanceled, "statement timeout", slowKeywordFillCursorTable},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			row.prepare(t, database)
			requireTheServerEndsTheRead(t, lane, database, "search_text_versions_fill", row.code, row.timeout, searchFillBounds(0))
		})
	}
}

func lockKeywordFillCursorTable(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that holds the lock: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `lock table public.search_text_versions_fill in access exclusive mode`); err != nil {
		t.Fatalf("lock search_text_versions_fill: %v", err)
	}
}

func slowKeywordFillCursorTable(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`drop table public.search_text_versions_fill`,
		`create view public.search_text_versions_fill as select 1 as id from pg_sleep(30)`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func requireTheServerEndsTheRead(t *testing.T, lane benchtime.Lane, database *store.Store, table, code, timeout string, bounds searchFillReadBounds) {
	t.Helper()
	traced := &readBounds{read: "select exists(select 1 from public." + table + ")", setting: strings.ReplaceAll(timeout, " ", "_")}
	var deadline bootClock = clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	var started time.Time
	if lane == benchtime.OnTheClock {
		deadline = clock.Real()
		started = time.Now()
	}
	_, err := searchFillTableHoldsRow(testwait.Context(t), storetest.TracedStore(t, database, traced).Pool, deadline, table, bounds)
	var took time.Duration
	if lane == benchtime.OnTheClock {
		took = time.Since(started)
	}
	switch {
	case !traced.seen:
		t.Errorf("the read of %s never sent %q; want the read searchFillTableHoldsRow sends", table, traced.read)
	case traced.err != nil:
		t.Errorf("read %s in the session of the read of %s: %v", traced.setting, table, traced.err)
	case traced.bound <= 0 || traced.bound >= bounds.client:
		t.Errorf("the read of %s ran under %s = %q; want a bound above 0 and shorter than the client's deadline, %v, so that the server ends the read first",
			table, traced.setting, traced.value, bounds.client)
	}
	state := store.ReadSQLState(err)
	if !state.Is(code) || !strings.Contains(state.PgError().Message, "due to "+timeout) {
		t.Errorf("the read of %s ended with %v; want Postgres's own error %s, canceling the statement due to %s", table, err, code, timeout)
	}
	if lane == benchtime.OnTheClock {
		t.Logf("the read of %s ended after %v under a %s of %q", table, took.Round(time.Millisecond), traced.setting, traced.value)
		if took >= bounds.client {
			t.Errorf("the read of %s took %v; want less than the client's deadline, %v", table, took.Round(time.Millisecond), bounds.client)
		}
	}
}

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

func deferralFields(fields []any) string {
	pairs := make([]string, 0, len(fields)/2)
	for i := 0; i+1 < len(fields); i += 2 {
		pairs = append(pairs, fmt.Sprintf("%v=%v", fields[i], fields[i+1]))
	}
	return strings.Join(pairs, " ")
}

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
