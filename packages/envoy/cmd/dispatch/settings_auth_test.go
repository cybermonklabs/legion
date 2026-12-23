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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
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
			// The refresh just confirmed the membership; the rotated store opens none of it all the same.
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
		const first, second = "https://first.example/id/CLUSTER", "https://second.example/id/CLUSTER"
		if boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": " " + first + " ", "DISPATCH_OIDC_AUDIENCE": "dispatch"}); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{URL: first}}) {
			t.Errorf("one bare issuer URL: OIDCIssuers = %q, want the one issuer, with no name", boot.OIDCIssuers)
		}
		named := "cipher=" + first + " , dispatch=" + second
		if boot := resolveWith(t, map[string]string{"DISPATCH_OIDC_ISSUER": named, "DISPATCH_OIDC_AUDIENCE": "dispatch"}); !slices.Equal(boot.OIDCIssuers, []oidc.NamedIssuer{{Name: "cipher", URL: first}, {Name: "dispatch", URL: second}}) {
			t.Errorf("two named issuers: OIDCIssuers = %q, want cipher and dispatch, in order", boot.OIDCIssuers)
		}
		refusedWith(t, map[string]string{"DISPATCH_OIDC_AUDIENCE": "dispatch"}, "DISPATCH_OIDC_ISSUER")
		// Each refusal names the entry by its place and never a URL of the value, where a
		// credential can be pasted.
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
	"DISPATCH_EXCLUSION_ROSTER_READERS": func(t *testing.T) {
		const setting = "DISPATCH_EXCLUSION_ROSTER_READERS"
		if got := resolveWith(t, map[string]string{setting: "ACME=roster-job OTHER=another-job"}).ExclusionRosterReaders; len(got) != 2 || got["ACME"] != "roster-job" || got["OTHER"] != "another-job" {
			t.Errorf("wrong project-to-service grants: %v", got)
		}
		if got := resolveWith(t, nil).ExclusionRosterReaders; len(got) != 0 {
			t.Errorf("unset setting admits a reader: %v", got)
		}
		for _, invalid := range []string{"*=roster-job", "ACME=", "ACME=*", "acme=roster-job", "ACME=roster-job ACME=other-job"} {
			refusedWith(t, map[string]string{setting: invalid}, setting)
		}
	},
	"DISPATCH_PROJECT_REPOSITORY_READERS": func(t *testing.T) {
		const reader, other = "system:serviceaccount:cipher:cipherd", "system:serviceaccount:legion:legion-worker"
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " " + reader + "\n\t" + other + " "}); !slices.Equal(boot.ProjectRepositoryReaders, []api.ServiceSubject{{Subject: reader}, {Subject: other}}) {
			t.Errorf("ProjectRepositoryReaders = %q, want each whitespace-separated subject, of no named issuer", boot.ProjectRepositoryReaders)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": " "}); boot.ProjectRepositoryReaders != nil {
			t.Errorf("a blank value: ProjectRepositoryReaders = %q, want none", boot.ProjectRepositoryReaders)
		}
		// Beside named issuers each entry names its issuer, and a token matches it only from that
		// issuer (TestEachListedSubjectIsAdmittedOnlyFromItsOwnIssuer).
		const bare, named = "https://first.example/id/CLUSTER", "cipher=https://first.example/id/CLUSTER,dispatch=https://second.example/id/CLUSTER"
		withIssuers := func(issuers, readers string) map[string]string {
			return map[string]string{"DISPATCH_OIDC_ISSUER": issuers, "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_PROJECT_REPOSITORY_READERS": readers}
		}
		if boot := resolveWith(t, withIssuers(named, reader+"=cipher "+other+"=dispatch")); !slices.Equal(boot.ProjectRepositoryReaders, []api.ServiceSubject{{Issuer: "cipher", Subject: reader}, {Issuer: "dispatch", Subject: other}}) {
			t.Errorf("entries naming their issuers: ProjectRepositoryReaders = %q, want each subject with its issuer", boot.ProjectRepositoryReaders)
		}
		refusedWith(t, withIssuers(named, reader), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "`+reader+`" no issuer, but DISPATCH_OIDC_ISSUER names its issuers, cipher, dispatch`)
		refusedWith(t, withIssuers(named, reader+"=broker"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer "broker" in the entry "`+reader+`=broker", which DISPATCH_OIDC_ISSUER does not hold: its issuers are cipher, dispatch`)
		refusedWith(t, withIssuers(named, "=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS gives the entry "=cipher" no subject`)
		refusedWith(t, withIssuers(bare, reader+"=cipher"), `DISPATCH_PROJECT_REPOSITORY_READERS names the issuer of the entry "`+reader+`=cipher", but DISPATCH_OIDC_ISSUER is unset or one bare issuer URL`)
		refusedWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": reader + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
		// The route the router serves: the listed subject's verified service-account token is
		// admitted and told the project is not held, and with the setting unset it is refused.
		t.Run("router", func(t *testing.T) {
			issuer := oidctest.New(t)
			key := issuer.PublishKey(t, "service-token-key")
			verifier := oidc.NewVerifierSet([]oidc.NamedIssuer{{URL: issuer.URL()}}, "dispatch")
			token := issuer.Mint(t, key, issuer.Claims(reader, "dispatch"))
			database := storetest.Open(t)
			read := func(boot bootConfig) (int, string) {
				request := httptest.NewRequest(http.MethodGet, "/api/v2/access/projects/GONE/repositories", nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				routerFor(t, boot, routes.AppContextOptions{Store: database, OIDC: verifier}).ServeHTTP(response, request)
				return response.Code, errorCode(response)
			}
			if status, code := read(resolveWith(t, map[string]string{"DISPATCH_PROJECT_REPOSITORY_READERS": reader})); status != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
				t.Errorf("listed: the read answered %d %s, want 404 PROJECT_NOT_FOUND", status, code)
			}
			if status, code := read(resolveWith(t, nil)); status != http.StatusForbidden || code != "PROJECT_REPOSITORY_READER_REQUIRED" {
				t.Errorf("unset: the read answered %d %s, want 403 PROJECT_REPOSITORY_READER_REQUIRED", status, code)
			}
		})
	},
	"DISPATCH_SESSION_MOVE_CONSUMERS": func(t *testing.T) {
		const watch = "system:serviceaccount:agent-sessions:agent-session-watch"
		if boot := resolveWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": " " + watch + " "}); !slices.Equal(boot.SessionMoveConsumers, []api.ServiceSubject{{Subject: watch}}) {
			t.Errorf("SessionMoveConsumers = %q, want the one subject, of no named issuer", boot.SessionMoveConsumers)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": " "}); boot.SessionMoveConsumers != nil {
			t.Errorf("a blank value: SessionMoveConsumers = %q, want none", boot.SessionMoveConsumers)
		}
		refusedWith(t, map[string]string{"DISPATCH_SESSION_MOVE_CONSUMERS": watch + "=cipher"}, "DISPATCH_OIDC_ISSUER is unset or one bare issuer URL")
	},
})

// brokerReceived is the call the secrets broker DISPATCH_AGENT_SECRETS_URL names receives, as
// "<method> <request URI> <Authorization>", when a signed-in human lists the credential requests
// awaiting them with the token DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE names.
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
