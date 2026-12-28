package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_AGENT_TOKEN": func(t *testing.T) {
		unset := signInEnvironment(nil)
		delete(unset, "DISPATCH_AGENT_TOKEN")
		for name, values := range map[string]map[string]string{
			"unset":      unset,
			"empty":      signInEnvironment(map[string]string{"DISPATCH_AGENT_TOKEN": ""}),
			"whitespace": signInEnvironment(map[string]string{"DISPATCH_AGENT_TOKEN": " \n "}),
		} {
			t.Run(name, func(t *testing.T) {
				boot, err := resolveBootConfig(envGetter(values))
				if err != nil {
					t.Fatalf("resolveBootConfig: %v, want a boot with no shared agent token", err)
				}
				if boot.AgentTokens != nil {
					t.Errorf("AgentTokens = %v, want none", boot.AgentTokens)
				}
				handler := routerFor(t, boot, routes.AppContextOptions{Store: storetest.Open(t)})
				if response := whoamiAs(handler, "agent-token", ""); response.Code != http.StatusUnauthorized {
					t.Errorf("GET /api/v1/whoami with agent-token, the shared token's value when it was set, answered %d %s, want 401", response.Code, response.Body.String())
				}
			})
		}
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
		if _, err := resolveBootConfig(envGetter(iapIdentityEnvironment(map[string]string{"DISPATCH_IDENTITY": "iap-proxy"}))); err == nil || !strings.HasPrefix(err.Error(), `DISPATCH_IDENTITY="iap-proxy"`) {
			t.Errorf("an identity of no form beside an IAP audience and a domain: err = %v, want the refusal of DISPATCH_IDENTITY", err)
		}
		if iap, err := resolveBootConfig(envGetter(iapIdentityEnvironment(nil))); err != nil || iap.IAPAudience != testIAPAudience {
			t.Errorf("iap: IAPAudience = %q, %v", iap.IAPAudience, err)
		}
		t.Run("router", func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
			request.Header.Set("X-Dispatch-User", "Alice@Example.com")
			response := httptest.NewRecorder()
			routerFor(t, header, routes.AppContextOptions{People: peopleStore(t), Store: storetest.Open(t)}).ServeHTTP(response, request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"login":"alice@example.com"`) {
				t.Errorf("DISPATCH_IDENTITY=header:X-Dispatch-User: GET /auth/whoami answered %d %s, want alice@example.com", response.Code, response.Body.String())
			}
		})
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
		t.Run("router", func(t *testing.T) {
			location, err := url.Parse(startSignIn(t, signInRouter(t, boot, peopleStore(t))).Header().Get("Location"))
			if err != nil || location.Query().Get("client_id") != "table-client" {
				t.Errorf("DISPATCH_SIGNIN_CLIENT_ID=table-client: GET /auth/start redirected to %v (%v), want client_id table-client", location, err)
			}
		})
	},
	"DISPATCH_SIGNIN_CLIENT_SECRET": func(t *testing.T) {
		secret := "table-" + "secret"
		pool := signInPool(t, "dispatch-client", secret)
		boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_CLIENT_SECRET": " " + secret + " "})
		if boot.SignInClientSecret != secret {
			t.Errorf("SignInClientSecret = %q", boot.SignInClientSecret)
		}
		refusedWith(t, map[string]string{"DISPATCH_SIGNIN_CLIENT_SECRET": ""}, "DISPATCH_SIGNIN_CLIENT_SECRET missing")
		t.Run("router", func(t *testing.T) {
			if response := poolSignIn(t, signInRouter(t, boot, peopleStore(t)), pool, "dispatch-members"); response.Code != http.StatusFound || !sessionCookieSet(response) {
				t.Errorf("%s%s: the callback answered %d %s, want a signed-in redirect", "DISPATCH_SIGNIN_CLIENT_SECRET", "="+secret, response.Code, response.Body.String())
			}
			wrongValues := map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL()}
			wrongValues["DISPATCH_SIGNIN_CLIENT_SECRET"] = "another-" + "secret"
			wrong := resolveWith(t, wrongValues)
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
		t.Run("router", func(t *testing.T) {
			people := peopleStore(t)
			entries := clocktest.New(time.Now())
			handler := signInRouterOn(t, boot, people, identity.NewCache(entries))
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
			entries.Advance(identity.IdentityCacheTTL)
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
		pool := signInPool(t, "dispatch-client", "client-secret")
		boot.SignInIssuer = pool.URL()
		t.Run("router", func(t *testing.T) {
			people := peopleStore(t)
			entries := clocktest.New(time.Now())
			handler := signInRouterOn(t, boot, people, identity.NewCache(entries))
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
			entries.Advance(identity.IdentityCacheTTL)
			pool.UpdateGrants(func(claims map[string]any) { claims["hd"] = "other.example" })
			if response := whoamiAfter(handler, member); response.Code != http.StatusUnauthorized {
				t.Errorf("an account that left example.com, past the hour: whoami answered %d %s, want 401", response.Code, response.Body.String())
			}
		})
	},
	"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": func(t *testing.T) {
		domains := map[string]string{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": "example.net,example.org"}
		without, err := resolveBootConfig(envGetter(googleSignInEnvironment(nil)))
		if err != nil {
			t.Fatalf("Google sign-in: %v", err)
		}
		with, err := resolveBootConfig(envGetter(googleSignInEnvironment(domains)))
		if err != nil {
			t.Fatalf("Google sign-in with DISPATCH_SIGNIN_WORKSPACE_DOMAINS: %v", err)
		}
		if !reflect.DeepEqual(with, without) {
			t.Errorf("DISPATCH_SIGNIN_WORKSPACE_DOMAINS changed the boot configuration:\n%+v\nwant\n%+v", with, without)
		}
		google := googleSignInEnvironment(domains)
		requireConfigCheck(t, google, 0, "config check: OK")
		google["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = "invalid-secret"
		if out := releaseResult(t, google, 1, "DISPATCH_PARENT_STATUS_RULE_PROJECTS: invalid", "migrate"); strings.Contains(out, "DISPATCH_SIGNIN_WORKSPACE_DOMAINS") {
			t.Errorf("migrate refused DISPATCH_SIGNIN_WORKSPACE_DOMAINS:\n%s", out)
		}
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
	"DISPATCH_DEV_SIGNIN": func(t *testing.T) {
		if boot, err := resolveBootConfig(devSignInEnvironment(nil)); err != nil || !boot.DevSignIn {
			t.Errorf("DISPATCH_DEV_SIGNIN=1: DevSignIn %t, %v", boot.DevSignIn, err)
		}
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN": "yes"}, "DISPATCH_DEV_SIGNIN")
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
		refusedWith(t, map[string]string{"DISPATCH_DEV_SIGNIN_SHARED_KEY": "harness-secret"}, "DISPATCH_DEV_SIGNIN_SHARED_KEY")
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
		a, b := devKey(t, "harness-secret"), devKey(t, "harness-secret")
		if session, ok := auth.VerifySession(cookieOf(t, "alice@example.com", a), b); !ok || session.Login != "alice@example.com" {
			t.Errorf("a cookie process A minted verified on process B as %#v, %t; want alice@example.com", session, ok)
		}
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
		if slices.Equal(devKey(t, "another-harness").Fingerprints(), a.Fingerprints()) {
			t.Error("two shared values derived one key")
		}
		if slices.Equal(devKey(t, "").Fingerprints(), devKey(t, "").Fingerprints()) {
			t.Error("two dev-sign-in processes with no shared value signed with one key")
		}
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
	"DISPATCH_TEST_OIDC_GIVE_UP": func(t *testing.T) {
		const name = "DISPATCH_TEST_OIDC_GIVE_UP"
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.OIDCGiveUp.IsZero() {
			t.Errorf("%s unset: OIDCGiveUp = %q, want the zero value (each read's own bound)", name, boot.OIDCGiveUp)
		}
		signedIn := requestIdentityFor(bootConfig{SignInIssuer: "https://id.example"}, testSigningKey, nil, nil, &oidc.CodeFlow{}, nil)
		cookie, ok := signedIn.(identity.CookieIdentity)
		if !ok || cookie.Membership == nil {
			t.Fatalf("%s unset: the identity of a sign-in issuer is %T, want a CookieIdentity with a membership", name, signedIn)
		}
		if chosen := cookie.Membership.Clock; chosen != nil {
			t.Errorf("%s unset: the membership refresh has the clock %T, want none (its own bound)", name, chosen)
		}
		for _, want := range []clock.Deadline{
			clock.DeadlineAt(time.Date(2026, time.December, 7, 12, 0, 0, 123456789, time.UTC), true),
			clock.DeadlineAt(time.Time{}, false),
		} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: want.String()})
			if got := boot.OIDCGiveUp; got.String() != want.String() {
				t.Errorf("%s=%q: OIDCGiveUp = %q, want %q", name, want, got, want)
			}
		}
		for _, invalid := range []string{"not-a-deadline", "10s", "0", "2026-12-07"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, invalid))
		}
		refusedWith(t, map[string]string{name: "none"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
		t.Run("readers", oidcGiveUpEndsEachIssuerRead)
	},
})

func oidcGiveUpEndsEachIssuerRead(t *testing.T) {
	pool := signInPool(t, cookieClientID, cookieClientSecret)
	pods := oidctest.New(t)
	pods.PublishKey(t, "pod-key")
	keys, signing := iapKeySet(t)
	assertion := iapAssertion(t, keys, signing, testIAPAudience, "example.com")
	for _, run := range []struct {
		name   string
		giveUp clock.Deadline
		ends   bool
	}{
		{"the test's give-up", clock.DeadlineAt(testwait.GiveUpAt(t)), false},
		{"a moment already past", clock.DeadlineAt(time.Now().Add(-time.Minute), true), true},
	} {
		ctx := testwait.Context(t)
		iap := iapBoot(t, keys, nil)
		iap.OIDCGiveUp = run.giveUp
		_, verified := requestIdentityFor(iap, testSigningKey, nil, nil, nil, nil).(identity.IAPIdentity).Verifier.Verify(ctx, assertion)
		signIn := bootConfig{SignInIssuer: pool.URL(), SignInClientID: cookieClientID, SignInClientSecret: cookieClientSecret, OIDCGiveUp: run.giveUp}
		services := bootConfig{OIDCIssuers: []oidc.NamedIssuer{{Name: "pods", URL: pods.URL()}}, OIDCAudience: "dispatch", OIDCGiveUp: run.giveUp}
		for reader, err := range map[string]error{
			"the sign-in issuer's discovery":          signInFlow(signIn).Discover(ctx),
			"the service-account issuer's discovery":  serviceTokenVerifier(services).Discover(ctx),
			"the Identity-Aware Proxy key-set's read": verified,
		} {
			if ended := err != nil; ended != run.ends {
				t.Errorf("%s under %s: err = %v, want an ended read %t", reader, run.name, err, run.ends)
			}
		}
	}
}
