package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func personalTokenOf(t *testing.T, database *store.Store, owner string) string {
	t.Helper()
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	plaintext := api.PersonalAgentTokenPrefix + base64.RawURLEncoding.EncodeToString(random)
	hash := sha256.Sum256([]byte(plaintext))
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes) values ($1, 'probe', $2, $3, '{person}')
	`, owner, hash[:], plaintext[len(api.PersonalAgentTokenPrefix):len(api.PersonalAgentTokenPrefix)+8]); err != nil {
		t.Fatalf("write a personal token of %s: %v", owner, err)
	}
	return plaintext
}

func routerBearerWhoami(handler http.Handler, origin, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, origin+"/api/v1/whoami", nil)
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func routerCookieMint(handler http.Handler, signIn *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/me/agent-tokens", strings.NewReader(`{"name":"from the browser"}`))
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("Origin", "http://dispatch.test")
	request.Header.Set("Content-Type", "application/json")
	for _, cookie := range signIn.Result().Cookies() {
		if cookie.Name == "dsession" {
			request.AddCookie(cookie)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestTheRouterMainBuildsHoldsATokenOfAPersonGoogleRefused(t *testing.T) {
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the test of a held person's token needs a disposable test database server")
	}
	t.Run("a domain sign-in", func(t *testing.T) {
		pool := signInPool(t, "dispatch-client", "client-secret")
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER": "1",
			"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_GROUP": "", "DISPATCH_SIGNIN_DOMAIN": "example.com",
		})
		database := storetest.Open(t)
		people := testPeople{PgPeopleStore: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil), pool: database.Pool}
		entries := clocktest.New(time.Now())
		handler := routerFor(t, boot, routes.AppContextOptions{
			SignIn: signInFlow(boot), People: people, Store: database, Sessions: peoplestore.NewPgSessionStore(database.Pool),
			IdentityCache: identity.NewCache(entries),
		})
		signIn := googleSignIn(t, handler, pool, "example.com")
		if signIn.Code != http.StatusFound || !sessionCookieSet(signIn) {
			t.Fatalf("alice's sign-in at the fake issuer: the callback answered %d %s, want a signed-in redirect", signIn.Code, signIn.Body.String())
		}
		token := personalTokenOf(t, database, "alice@example.com")
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusOK {
			t.Fatalf("alice's personal token while the issuer confirms her: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
		}
		setHold := func(earlier string) {
			t.Helper()
			if _, err := database.Pool.Exec(context.Background(), `
				update people set held_since = case when $2 <> '' then clock_timestamp() end, held_earlier_sub = nullif($2, '') where email = $1
			`, "alice@example.com", earlier); err != nil {
				t.Fatal(err)
			}
		}
		setHold("g-earlier")
		if response := routerCookieMint(handler, signIn); response.Code != http.StatusUnauthorized || errorCode(response) != "MEMBERSHIP_HELD" {
			t.Fatalf("alice's browser mint while another account's sign-in holds her address: POST /api/v1/me/agent-tokens = %d %s, want 401 MEMBERSHIP_HELD", response.Code, response.Body.String())
		}
		setHold("")
		if response := routerCookieMint(handler, signIn); response.Code != http.StatusCreated {
			t.Fatalf("alice's browser mint once that hold is gone: POST /api/v1/me/agent-tokens = %d %s, want 201", response.Code, response.Body.String())
		}
		pool.RefuseRefreshOf("alice@example.com")
		ageConfirmation(t, people, "alice@example.com")
		// The token's answer, the person's hold facts with it, was kept at its first lookup, and this
		// process decides a lapse of confirmation from a read at most IdentityCacheTTL old: past that,
		// it reads her row again and asks the issuer, which refuses.
		entries.Advance(identity.IdentityCacheTTL)
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusUnauthorized || errorCode(response) != "MEMBERSHIP_HELD" {
			t.Fatalf("alice's personal token once the issuer refused her refresh, past the hour: GET /api/v1/whoami = %d %s, want 401 MEMBERSHIP_HELD", response.Code, response.Body.String())
		}
		// The refusal recorded the hold on her row, but the token's answer this process keeps was read
		// before it, so each lookup still reads her row again. Once that answer lapses, the next lookup
		// reads the recorded hold and keeps it in the token's answer.
		var recorded bool
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(held_since > signed_in_at, false) from people where email = $1
		`, "alice@example.com").Scan(&recorded); err != nil || !recorded {
			t.Fatalf("alice's row once the issuer refused her refresh: hold recorded = %v (%v), want true", recorded, err)
		}
		entries.Advance(identity.IdentityCacheTTL)
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusUnauthorized || errorCode(response) != "MEMBERSHIP_HELD" {
			t.Fatalf("alice's personal token looked up again with her hold recorded: GET /api/v1/whoami = %d %s, want 401 MEMBERSHIP_HELD", response.Code, response.Body.String())
		}
		// That held answer is now kept, and the fake clock does not move again: only the sign-in's own
		// drop of this process's kept answers can let her token through.
		if again := googleSignIn(t, handler, pool, "example.com"); again.Code != http.StatusFound || !sessionCookieSet(again) {
			t.Fatalf("alice's sign-in again at the fake issuer: the callback answered %d %s, want a signed-in redirect", again.Code, again.Body.String())
		}
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusOK {
			t.Fatalf("alice's personal token right after her sign-in released the hold, with no time passed: GET /api/v1/whoami = %d %s, want 200 (the sign-in must drop this process's saved answers)", response.Code, response.Body.String())
		}
	})
	t.Run("a dev sign-in", func(t *testing.T) {
		boot, err := resolveBootConfig(devSignInEnvironment(nil))
		if err != nil {
			t.Fatal(err)
		}
		database := storetest.Open(t)
		people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
		handler := routerFor(t, boot, routes.AppContextOptions{ServerURL: devSignInOrigin, People: people, Store: database})
		token := personalTokenOf(t, database, "alice@example.com")
		if response := routerBearerWhoami(handler, devSignInOrigin, token); response.Code != http.StatusOK {
			t.Fatalf("a personal token on a dev sign-in server: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
		}
	})
}
