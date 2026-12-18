package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// TestTheRouterMainBuildsHoldsATokenOfAPersonGoogleRefused: main hands the router the sign-in's
// membership as the reader of whether a credential's person is held (appContextOptions). Under
// DISPATCH_SIGNIN_DOMAIN, against a fake issuer in Google's place, alice signs in and her personal
// token answers 200. Once the issuer refuses her refresh and her confirmation is two hours old, the
// token's next request refreshes through that membership and is refused 401 MEMBERSHIP_HELD. A dev
// sign-in server's cookie identity holds no membership, and main hands its router none: a personal
// token there answers 200, where a nil membership handed on would be called and fail the request.
//
// Control: drop the hand-off from appContextOptions. alice's token answers 200 after the refusal,
// and the test fails naming it.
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
		people := testPeople{PgPeopleStore: store.NewPgPeopleStore(database.Pool, testSigningKey, nil), pool: database.Pool}
		handler := routerFor(t, boot, routes.AppContextOptions{SignIn: signInFlow(boot), People: people, Store: database})
		if response := googleSignIn(t, handler, pool, "example.com"); response.Code != http.StatusFound || !sessionCookieSet(response) {
			t.Fatalf("alice's sign-in at the fake issuer: the callback answered %d %s, want a signed-in redirect", response.Code, response.Body.String())
		}
		token := personalTokenOf(t, database, "alice@example.com")
		if response := routerBearerWhoami(handler, "http://dispatch.test", token); response.Code != http.StatusOK {
			t.Fatalf("alice's personal token while the issuer confirms her: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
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
		people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
		handler := routerFor(t, boot, routes.AppContextOptions{ServerURL: devSignInOrigin, People: people, Store: database})
		token := personalTokenOf(t, database, "alice@example.com")
		if response := routerBearerWhoami(handler, devSignInOrigin, token); response.Code != http.StatusOK {
			t.Fatalf("a personal token on a dev sign-in server: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
		}
	})
}
