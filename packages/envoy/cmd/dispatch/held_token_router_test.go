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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// personalTokenOf writes a personal token of owner holding the person scope straight to the
// database's agent_tokens, as a mint stores one, and answers its plaintext.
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

// routerBearerWhoami answers GET /api/v1/whoami at origin from handler, the token presented as a
// bearer.
func routerBearerWhoami(handler http.Handler, origin, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, origin+"/api/v1/whoami", nil)
	request.RemoteAddr = "127.0.0.1:40000"
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// routerCookieMint answers POST /api/v1/me/agent-tokens from handler with the session cookie
// signIn set, from Dispatch's own page.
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

// TestTheRouterMainBuildsHoldsATokenOfAPersonGoogleRefused: main hands the router the sign-in's
// membership as the reader of whether a credential's person is held (appContextOptions). Under
// DISPATCH_SIGNIN_DOMAIN, against a fake issuer in Google's place, alice signs in and her personal
// token answers 200. Once the issuer refuses her refresh and her confirmation is two hours old, the
// token's next request refreshes through that membership and is refused 401 MEMBERSHIP_HELD. A dev
// sign-in server's cookie identity holds no membership, and main hands its router none: a personal
// token there answers 200, where a nil membership handed on would be called and fail the request.
// While another Google account's sign-in holds alice's address, her browser's mint, which the
// router's people store locks, is refused 401 MEMBERSHIP_HELD, and is served once that hold is gone.
//
// Controls: drop the hand-off from appContextOptions, and alice's token answers 200 after the
// refusal; hand the API no people locks, and her browser's mint under the other account's hold
// answers 201. The test fails naming each.
func TestTheRouterMainBuildsHoldsATokenOfAPersonGoogleRefused(t *testing.T) {
	// Not parallel: the refused token's request is refused only once the membership's refresh has
	// finished inside its 2-second wait (identity's standingWait), a bound on the wall clock that
	// the package's parallel load can pass.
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
		handler := routerFor(t, boot, routes.AppContextOptions{
			SignIn: signInFlow(boot), People: people, Store: database, Sessions: peoplestore.NewPgSessionStore(database.Pool),
		})
		signIn := googleSignIn(t, handler, pool, "example.com")
		if signIn.Code != http.StatusFound || !sessionCookieSet(signIn) {
			t.Fatalf("alice's sign-in at the fake issuer: the callback answered %d %s, want a signed-in redirect", signIn.Code, signIn.Body.String())
		}
		token := personalTokenOf(t, database, "alice@example.com")
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusOK {
			t.Fatalf("alice's personal token while the issuer confirms her: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
		}
		// Another Google account's sign-in to alice's address holds it and leaves her browser its
		// session; the router hands the API the people store's row lock, under which a mint reads
		// that hold.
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
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusUnauthorized || errorCode(response) != "MEMBERSHIP_HELD" {
			t.Fatalf("alice's personal token once the issuer refused her refresh, past the hour: GET /api/v1/whoami = %d %s, want 401 MEMBERSHIP_HELD", response.Code, response.Body.String())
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
