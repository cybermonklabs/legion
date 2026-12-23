package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCookieRequestRecordsLastRequestOnlyWithoutAConfirmer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	keys := auth.SingleSigningKey("test-cookie-key")
	people := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	const login = "push-request@example.test"
	if err := people.SignIn(ctx, login, "test-refresh-token", ""); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, keys, true))
	if err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T) *time.Time {
		t.Helper()
		var at *time.Time
		if err := database.Pool.QueryRow(ctx, `select last_request_at from people where email = $1`, login).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://dispatch.example/", nil)
	request.AddCookie(cookie)
	withConfirmer := requestIdentityFor(bootConfig{SignInIssuer: "https://id.example"}, keys, people, sessions, &oidc.CodeFlow{}, nil)
	if got, err := withConfirmer.Login(request); got != login || err != nil {
		t.Fatalf("confirmed cookie login = %q, %v", got, err)
	}
	if at := read(t); at != nil {
		t.Errorf("a cookie with a membership confirmer wrote last_request_at: %s", at)
	}
	cache := identity.NewCache(nil)
	withoutConfirmer := requestIdentityFor(bootConfig{DevSignIn: true}, keys, people, sessions, nil, cache)
	for _, repeat := range []bool{false, true} {
		previous := read(t)
		if got, err := withoutConfirmer.Login(request); got != login || err != nil {
			t.Fatalf("cookie login = %q, %v", got, err)
		}
		if at := read(t); at == nil || repeat && (previous == nil || !at.Equal(*previous)) {
			t.Errorf("last_request_at after a cookie request (repeat %t) = %v, previous = %v", repeat, at, previous)
		}
	}
	var old time.Time
	if err := database.Pool.QueryRow(ctx, `update people set last_request_at = now() - interval '2 hours' where email = $1 returning last_request_at`, login).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if got, err := withConfirmer.Login(request); got != login || err != nil {
		t.Fatalf("confirmed cookie login with an old request = %q, %v", got, err)
	}
	if at := read(t); at == nil || !at.Equal(old) {
		t.Errorf("a cookie with a membership confirmer changed the old last_request_at: %v, want %s", at, old)
	}
	cache.ForgetLogin(login)
	if got, err := withoutConfirmer.Login(request); got != login || err != nil {
		t.Fatalf("cookie login with an old request = %q, %v", got, err)
	}
	if at := read(t); at == nil || !at.After(old.Add(time.Hour)) {
		t.Errorf("an old last_request_at did not advance: %v, previous = %s", at, old)
	}
}

func retirePlainRefreshTokensJob(t *testing.T) bootRepairJob {
	t.Helper()
	const name = "retire-plain-refresh-tokens"
	for _, job := range bootRepairJobs[:] {
		if job.name == name {
			return job
		}
	}
	t.Fatalf("no boot repair job named %q", name)
	return bootRepairJob{}
}

// A retirement attempt stops at the repair pass's 30-second bound even when the issuer never
// answers. Each revocation's own 10-second bound runs on the same fake clock. The issuer receives
// the second request at 10 s and the third at 20 s. At 30 s the pass ends, the fourth request is
// never sent, and all four tokens stay in their rows for the next attempt.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestRetirePlainRefreshTokensStopsAtItsPassBound(t *testing.T) {
	ctx := context.Background()
	pool := signInPool(t, "dispatch-client", "client-secret")
	pool.DelayRevocation(stagedPastTheRun)
	boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL()})
	fake := clocktest.New(time.Now())
	signIn := signInFlowOn(boot, fake)
	database := storetest.Open(t)
	tokens := []string{"plain-token-1", "plain-token-2", "plain-token-3", "plain-token-4"}
	for i, token := range tokens {
		if _, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at) values ($1, $2, now())`, []string{"a@d.example", "b@d.example", "c@d.example", "d@d.example"}[i], token); err != nil {
			t.Fatal(err)
		}
	}
	people, _, err := openPeople(boot, t.TempDir(), database.Pool, signIn)
	if err != nil {
		t.Fatalf("openPeople: %v", err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	bound := fake.Now().Add(bootRepairPassTimeout)
	retired := make(chan struct{})
	job := retirePlainRefreshTokensJob(t)
	go func() {
		defer close(retired)
		if runBootRepairPass(ctx, fake, job, &bootRepairDeps{people: people, canRevoke: true}) {
			t.Error("the pass reported done with unrecalled tokens")
		}
	}()
	fake.AwaitArmedAt(t, "the retirement's pass bound", bound)
	// The store main builds revokes through the pool's code flow, which discovers the pool on the
	// first revocation: without it every token would fail at once with no request made, and the
	// bounds would end a retirement that waited on nothing. Each revocation arms its own bound on
	// the fake before it is sent, and the test moves the fake to that bound only once the pool holds
	// it; the third's bound falls at the retirement's.
	for held := 1; held <= 3; held++ {
		testwait.Until(t, fmt.Sprintf("revocation %d to reach the pool that never answers", held), func() (int, bool) {
			sent := len(pool.RevocationRequests())
			return sent, sent >= held
		})
		ends, armedThere := fake.Now().Add(oidc.TokenTimeout), 1
		if ends.Equal(bound) {
			armedThere = 2
		}
		fake.AwaitArmedCountAt(t, fmt.Sprintf("the bound of revocation %d, oidc.TokenTimeout on the code flow's clock", held), ends, armedThere)
		if sent := len(pool.RevocationRequests()); sent != held {
			t.Fatalf("the pool received %d revocations while it held revocation %d, before its bound; want %d", sent, held, held)
		}
		select {
		case <-retired:
			t.Fatalf("the retirement returned while the pool held revocation %d, before its bound", held)
		default:
		}
		fake.Advance(oidc.TokenTimeout)
	}
	testwait.Receive(t, "the retirement to return at its bound", retired)
	// The bound ends the retirement on the context the revocations run on, so the token after the
	// held one fails on that context without reaching the pool. A retirement that ignored it would
	// send the fourth token once the third revocation's own bound passed, and wait out its bound too.
	if sent := len(pool.RevocationRequests()); sent != 3 {
		t.Errorf("the pool received %d revocations, want 3: the retirement's bound must end the token after the held one before it is sent", sent)
	}
	out := logs.String()
	if !strings.Contains(out, "retired the refresh tokens stored in plain text") || !strings.Contains(out, "retired=0 failed=4") {
		t.Errorf("logged, want the counts retired=0 failed=4:\n%s", out)
	}
	for _, token := range tokens {
		if strings.Contains(out, token) {
			t.Errorf("the log carries %s:\n%s", token, out)
		}
	}
	var kept int
	if err := database.Pool.QueryRow(ctx, `select count(*) from people where refresh_token like 'plain-token-%'`).Scan(&kept); err != nil || kept != len(tokens) {
		t.Errorf("%d rows still hold their token (%v), want all %d left for the next pass", kept, err, len(tokens))
	}
}

// The retirement cannot send a revocation to an undiscovered issuer and leaves each token in
// its row for the next attempt.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestRetirePlainRefreshTokensAgainstAnUndiscoveredPoolKeepsEveryToken(t *testing.T) {
	ctx := context.Background()
	pool := signInPool(t, "dispatch-client", "client-secret")
	pool.FailDiscovery(http.StatusServiceUnavailable)
	boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL()})
	database := storetest.Open(t)
	for _, email := range []string{"a@d.example", "b@d.example"} {
		if _, err := database.Pool.Exec(ctx, `insert into people (email, refresh_token, confirmed_at) values ($1, $2, now())`, email, "plain-token-"+email); err != nil {
			t.Fatal(err)
		}
	}
	people, _, err := openPeople(boot, t.TempDir(), database.Pool, signInFlow(boot))
	if err != nil {
		t.Fatalf("openPeople: %v", err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	if runBootRepairPass(ctx, clock.Real(), retirePlainRefreshTokensJob(t), &bootRepairDeps{people: people, canRevoke: true}) {
		t.Error("the pass reported done with unrecalled tokens")
	}
	if out := logs.String(); !strings.Contains(out, "retired=0 failed=2") {
		t.Errorf("logged, want the counts retired=0 failed=2:\n%s", out)
	}
	if got := pool.RevocationRequests(); len(got) != 0 {
		t.Errorf("the pool's revocation endpoint was sent %d tokens before its discovery answered, want none", len(got))
	}
	var kept int
	if err := database.Pool.QueryRow(ctx, `select count(*) from people where refresh_token like 'plain-token-%'`).Scan(&kept); err != nil || kept != 2 {
		t.Errorf("%d rows still hold their token (%v), want both left for the next pass", kept, err)
	}
}

// A Google outage does not sign anyone out. A signed-in person whose hourly confirmation has
// lapsed while the sign-in issuer's token endpoint answers 503 is refused 503 SIGNIN_UNAVAILABLE by
// a page route (/auth/whoami) and by the API (/api/v1/whoami), never 401 or 500; once the issuer
// answers, the same cookie is served 200 by both after one refresh.
func TestASignInIssuerOutageAnswersThePageAndTheAPI503AndKeepsTheCookie(t *testing.T) {
	t.Parallel()
	pool := signInPool(t, "dispatch-client", "client-secret")
	boot := resolveWith(t, map[string]string{"DISPATCH_SIGNIN_ISSUER": pool.URL(), "DISPATCH_SIGNIN_GROUP": "dispatch-members"})
	people := peopleStore(t)
	handler := signInRouter(t, boot, people)
	signedIn := poolSignIn(t, handler, pool, "dispatch-members")
	if signedIn.Code != http.StatusFound || !sessionCookieSet(signedIn) {
		t.Fatalf("the sign-in: %d %s, want a signed-in redirect", signedIn.Code, signedIn.Body.String())
	}
	ask := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
		for _, cookie := range signedIn.Result().Cookies() {
			if cookie.Name == "dsession" {
				request.AddCookie(cookie)
			}
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	ageConfirmation(t, people, "alice@example.com")
	pool.FailToken(http.StatusServiceUnavailable, "")
	for _, path := range []string{"/auth/whoami", "/api/v1/whoami"} {
		if response := ask(path); response.Code != http.StatusServiceUnavailable || errorCode(response) != "SIGNIN_UNAVAILABLE" {
			t.Errorf("GET %s past the hour while the token endpoint answers 503: %d %s, want 503 SIGNIN_UNAVAILABLE", path, response.Code, response.Body.String())
		}
	}
	pool.FailToken(0, "")
	for _, path := range []string{"/auth/whoami", "/api/v1/whoami"} {
		if response := ask(path); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "alice@example.com") {
			t.Errorf("GET %s with the same cookie once the issuer answers: %d %s, want 200 naming alice@example.com", path, response.Code, response.Body.String())
		}
	}
}
