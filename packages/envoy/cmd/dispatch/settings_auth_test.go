package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_SIGNING_KEY": func(t *testing.T) {
		t.Parallel()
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
		t.Run("people store", func(t *testing.T) {
			database := storetest.Open(t)
			if err := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("table-key"), nil).SignIn(context.Background(), "alice@example.com", "refresh-sealed", ""); err != nil {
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
			handler := signInRouter(t, boot, peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil))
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
			rotated := signInRouter(t, boot, peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("rotated-signing-key"), nil))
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
		t.Parallel()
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
		const first, second = "https://first.example/id/CLUSTER", "https://second.example/id/CLUSTER"
		if boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": " " + first + " ", "DISPATCH_OIDC_AUDIENCE": "dispatch"}); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{URL: first}}) {
			t.Errorf("one bare issuer URL: OIDCIssuers = %q, want the one issuer, with no name", boot.OIDCIssuers)
		}
		named := "cipher=" + first + " , dispatch=" + second
		if boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": named, "DISPATCH_OIDC_AUDIENCE": "dispatch"}); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{Name: "cipher", URL: first}, {Name: "dispatch", URL: second}}) {
			t.Errorf("two named issuers: OIDCIssuers = %q, want cipher and dispatch, in order", boot.OIDCIssuers)
		}
		refusedWith(t, map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch"}, "DISPATCH_OIDC_ISSUER")
		for value, naming := range map[string]string{
			first + ",dispatch=" + second:                    "DISPATCH_OIDC_ISSUER entry 1 gives its issuer no name beside other entries",
			"cipher=" + first + ",,dispatch=" + second:       "DISPATCH_OIDC_ISSUER entry 2 must be <name>=<issuer URL>",
			"Cipher=" + first + ",dispatch=" + second:        "DISPATCH_OIDC_ISSUER entry 1 must be <name>=<issuer URL>",
			"cipher=first.example,dispatch=" + second:        "DISPATCH_OIDC_ISSUER entry 1 must be <name>=<issuer URL>",
			"cipher=" + first + ",cipher=" + second:          "DISPATCH_OIDC_ISSUER entries 1 and 2 give the name cipher to two issuers",
			"cipher=" + first + ",dispatch=" + first:         "DISPATCH_OIDC_ISSUER entries 1 and 2 name one issuer URL, as cipher and as dispatch",
			"cipher=" + first + ",dispatch=" + second + "?x": "DISPATCH_OIDC_ISSUER entry 2 cannot be read: it holds a query or a fragment",
		} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_OIDC_ISSUER": value, "DISPATCH_OIDC_AUDIENCE": "dispatch"}))
			if err == nil || !strings.Contains(err.Error(), naming) {
				t.Errorf("DISPATCH_OIDC_ISSUER=%q: err = %v, want a refusal naming %q", value, err, naming)
			} else if strings.Contains(err.Error(), "example") {
				t.Errorf("DISPATCH_OIDC_ISSUER=%q: the refusal %q names a URL of the value", value, err)
			}
		}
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
		missing := filepath.Join(t.TempDir(), "missing")
		if boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": missing}); boot.AgentSecretsTokenFile != missing {
			t.Errorf("AgentSecretsTokenFile = %q, want the path a boot does not read", boot.AgentSecretsTokenFile)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": missing}); boot.AgentSecretsTokenFile != "" {
			t.Errorf("no broker: AgentSecretsTokenFile = %q", boot.AgentSecretsTokenFile)
		}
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
	},
	googleAudienceSetting: func(t *testing.T) {
		const cluster = "https://cluster.example/id/CLUSTER"
		google := oidc.NamedIssuer{Name: googleIssuerName, URL: oidc.GoogleIssuer, Audience: "dispatch-google"}
		if boot := resolveWith(t, map[string]string{googleAudienceSetting: " dispatch-google "}); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{google}) {
			t.Errorf("the Google audience alone: OIDCIssuers = %+v, want Google's issuer alone, with its own audience", boot.OIDCIssuers)
		}
		beside := map[string]string{"DISPATCH_OIDC_ISSUER": "cluster=" + cluster, "DISPATCH_OIDC_AUDIENCE": "dispatch", googleAudienceSetting: "dispatch-google"}
		if boot := resolveWith(t, beside); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{Name: "cluster", URL: cluster}, google}) || boot.OIDCAudience != "dispatch" {
			t.Errorf("beside a named issuer: OIDCIssuers = %+v, audience %q, want cluster then Google, and the cluster's audience dispatch", boot.OIDCIssuers, boot.OIDCAudience)
		}
		if boot := resolveWith(t, map[string]string{googleAudienceSetting: " "}); len(boot.OIDCIssuers) != 0 {
			t.Errorf("a blank Google audience: OIDCIssuers = %+v, want none", boot.OIDCIssuers)
		}
		for issuer, naming := range map[string]string{
			cluster:                               "a bare DISPATCH_OIDC_ISSUER URL names no issuer beside it",
			"google=" + cluster:                   "DISPATCH_OIDC_ISSUER names an issuer google",
			"cluster=https://accounts.google.com": "DISPATCH_OIDC_ISSUER names Google's issuer",
		} {
			refusedWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": issuer, "DISPATCH_OIDC_AUDIENCE": "dispatch", googleAudienceSetting: "dispatch-google"}, naming)
		}
	},
	roleFrontSetting: func(t *testing.T) {
		enforce := map[string]string{roleFrontSetting: " enforce ", roleGroupSetting: "access-dispatch-{role}@example.com", rolePrincipalPrefixSetting: "wp-", googleAudienceSetting: "dispatch-google"}
		boot := resolveWith(t, enforce)
		if !boot.RoleFront.Enforced() || !appContextOptions(boot, routes.AppContextOptions{}).RoleFront.Enforced() {
			t.Errorf("%s=enforce: the role front is not enforced in the boot or in the server's options", roleFrontSetting)
		}
		for _, off := range []string{"", "off"} {
			if boot := resolveWith(t, map[string]string{roleFrontSetting: off}); boot.RoleFront.Enforced() || appContextOptions(boot, routes.AppContextOptions{}).RoleFront.Enforced() {
				t.Errorf("%s=%q: the role front is enforced, want off", roleFrontSetting, off)
			}
		}
		refusedWith(t, map[string]string{roleFrontSetting: "Enforce", roleGroupSetting: enforce[roleGroupSetting], rolePrincipalPrefixSetting: "wp-"}, roleFrontSetting+" must be off or enforce")
		refusedWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: enforce[roleGroupSetting], rolePrincipalPrefixSetting: "wp-"}, roleFrontSetting+" is enforce, and Dispatch verifies no service-account token")
		if boot := resolveWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: enforce[roleGroupSetting], rolePrincipalPrefixSetting: "wp-",
			"DISPATCH_OIDC_ISSUER": "https://cluster.example/id/CLUSTER", "DISPATCH_OIDC_AUDIENCE": "dispatch"}); !boot.RoleFront.Enforced() {
			t.Errorf("%s=enforce with DISPATCH_OIDC_ISSUER alone: the role front is not enforced", roleFrontSetting)
		}
	},
	roleGroupSetting: func(t *testing.T) {
		const form = "access-dispatch-{role}@example.com"
		if boot := resolveWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: " " + form + " ", rolePrincipalPrefixSetting: "wp-", googleAudienceSetting: "dispatch-google"}); boot.RoleFront.Group("admin") != "access-dispatch-admin@example.com" {
			t.Errorf("%s=%s: the admin role's group is %q, want access-dispatch-admin@example.com", roleGroupSetting, form, boot.RoleFront.Group("admin"))
		}
		if boot := resolveWith(t, map[string]string{roleGroupSetting: form}); boot.RoleFront.Enforced() || boot.RoleFront.Group("admin") != "access-dispatch-admin@example.com" {
			t.Errorf("%s set with the front off: enforced %t, admin group %q, want off and the form read", roleGroupSetting, boot.RoleFront.Enforced(), boot.RoleFront.Group("admin"))
		}
		refusedWith(t, map[string]string{roleFrontSetting: "enforce", rolePrincipalPrefixSetting: "wp-"}, roleGroupSetting+" is required when "+roleFrontSetting+" is enforce")
		refusedWith(t, map[string]string{roleGroupSetting: "access-dispatch-admin@example.com"}, roleGroupSetting+" must be one lowercase group address")
		for _, unnamed := range []string{"access+{role}@example.com", strings.Repeat("a", 48) + "-{role}@example.com"} {
			refusedWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: unnamed, rolePrincipalPrefixSetting: "wp-"}, roleGroupSetting+" gives the role admin a group")
			if boot := resolveWith(t, map[string]string{roleGroupSetting: unnamed}); boot.RoleFront.Enforced() {
				t.Errorf("%s=%s with the front off: enforced, want off and no refusal", roleGroupSetting, unnamed)
			}
		}
	},
	rolePrincipalPrefixSetting: func(t *testing.T) {
		boot := resolveWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: "access-dispatch-{role}@example.com", rolePrincipalPrefixSetting: " wp- ", googleAudienceSetting: "dispatch-google"})
		if name, ok := boot.RoleFront.WorkloadPrincipal("wp-cipher@project.iam.gserviceaccount.com"); !ok || name != "cipher" {
			t.Errorf("%s=wp-: wp-cipher@project.iam.gserviceaccount.com reads as workload principal %q, %t, want cipher", rolePrincipalPrefixSetting, name, ok)
		}
		if _, ok := boot.RoleFront.WorkloadPrincipal("cipher@project.iam.gserviceaccount.com"); ok {
			t.Errorf("%s=wp-: cipher@project.iam.gserviceaccount.com reads as a workload principal", rolePrincipalPrefixSetting)
		}
		refusedWith(t, map[string]string{roleFrontSetting: "enforce", roleGroupSetting: "access-dispatch-{role}@example.com"}, rolePrincipalPrefixSetting+" is required when "+roleFrontSetting+" is enforce")
		refusedWith(t, map[string]string{rolePrincipalPrefixSetting: "WP_"}, rolePrincipalPrefixSetting+" must be the lowercase start")
	},
})

func brokerReceived(t *testing.T, token string) string {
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
