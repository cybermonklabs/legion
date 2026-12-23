package main

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func githubLinkSettings(overrides map[string]string) map[string]string {
	values := map[string]string{
		"DISPATCH_APP_CLIENT_ID":             "Iv1.principal-rows",
		"DISPATCH_GITHUB_LINK_CALLBACK_URL":  principalCallback,
		"DISPATCH_GITHUB_LINK_CLIENT_SECRET": "github-link-not-a-secret",
		"DISPATCH_GITHUB_WEB_ORIGIN":         principalGithubWebOrigin,
	}
	maps.Copy(values, overrides)
	return values
}

const principalOrigin = "http://dispatch.test"

const (
	principalCallback        = principalOrigin + "/auth/github/callback"
	principalGithubWebOrigin = "http://127.0.0.1:9"
)

type principalDatabase struct {
	database *store.Store
	sessions *peoplestore.PgSessionStore
}

func newPrincipalDatabase(t *testing.T) principalDatabase {
	t.Helper()
	database := storetest.Open(t)
	return principalDatabase{database: database, sessions: peoplestore.NewPgSessionStore(database.Pool)}
}

func (d principalDatabase) process(t *testing.T, pool *oidctest.Issuer, keys auth.SigningKeys) http.Handler {
	t.Helper()
	return d.processOn(t, pool, keys, nil)
}

func (d principalDatabase) processOn(t *testing.T, pool *oidctest.Issuer, keys auth.SigningKeys, cache *identity.Cache) http.Handler {
	t.Helper()
	boot := resolveWith(t, githubLinkSettings(map[string]string{
		"DISPATCH_SIGNIN_ISSUER": pool.URL(),
		"DISPATCH_SIGNIN_GROUP":  "dispatch-members",
	}))
	return routerFor(t, boot, routes.AppContextOptions{
		People:        peoplestore.NewPgPeopleStore(d.database.Pool, keys, nil),
		ServerURL:     principalOrigin,
		Sessions:      d.sessions,
		SignIn:        signInFlow(boot, oidc.WithWaitArm(testwait.BoundArm(t))),
		SigningKey:    keys,
		Store:         d.database,
		IdentityCache: cache,
	})
}

func poolPerson(email, subject string) map[string]any {
	return map[string]any{
		"sub":              subject,
		"cognito:username": "ExampleIdP_" + email,
		"cognito:groups":   []string{"dispatch-members"},
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	}
}

type browser []*http.Cookie

func verifiedSignIn(t *testing.T, handler http.Handler, pool *oidctest.Issuer, claims map[string]any) browser {
	t.Helper()
	response := codeFlowSignIn(t, handler, pool, claims)
	if response.Code != http.StatusFound || !sessionCookieSet(response) {
		t.Fatalf("the verified sign-in: %d %s, want a signed-in redirect", response.Code, response.Body.String())
	}
	return heldCookies(response)
}

func heldCookies(response *httptest.ResponseRecorder) browser {
	var held browser
	for _, cookie := range response.Result().Cookies() {
		if cookie.Value != "" && cookie.MaxAge >= 0 {
			held = append(held, cookie)
		}
	}
	return held
}

func principalCookies(t *testing.T, handler http.Handler, b browser) browser {
	t.Helper()
	requirePrincipal(t, "the verified browser whose principal cookies are sought", handler, b)
	var binding browser
	for index, cookie := range b {
		if cookie.Name == "dsession" {
			continue
		}
		without := slices.Concat(b[:index], b[index+1:])
		if ask(handler, http.MethodGet, "/api/v1/me/github-account", without).Code == http.StatusForbidden {
			binding = append(binding, cookie)
		}
	}
	if len(binding) == 0 {
		t.Fatalf("no cookie of %v but the session cookie binds the verified principal", b)
	}
	return binding
}

func sessionOf(t *testing.T, b browser) *http.Cookie {
	t.Helper()
	for _, cookie := range b {
		if cookie.Name == "dsession" {
			return cookie
		}
	}
	t.Fatalf("browser %v holds no session cookie", b)
	return nil
}

func legacySession(t *testing.T, d principalDatabase, email string, keys auth.SigningKeys) *http.Cookie {
	t.Helper()
	generation, err := d.sessions.EnsureSession(context.Background(), email)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(email, generation, keys, false))
	if err != nil {
		t.Fatal(err)
	}
	return cookie
}

func ask(handler http.Handler, method, path string, b browser) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, principalOrigin+path, nil)
	request.Header.Set("Origin", principalOrigin)
	for _, cookie := range b {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requirePrincipal(t *testing.T, what string, handler http.Handler, b browser) {
	t.Helper()
	for _, path := range []string{"/api/v1/me/github-account", "/api/v2/me/github-account"} {
		if response := ask(handler, http.MethodGet, path, b); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":`) {
			t.Errorf("%s: GET %s: %d %s, want 200 with the account's state for a verified browser principal", what, path, response.Code, response.Body.String())
		}
	}
	start := ask(handler, http.MethodPost, "/auth/github/start", b)
	location, err := url.Parse(start.Header().Get("Location"))
	if !isRedirect(start.Code) || err != nil || location.Scheme+"://"+location.Host != principalGithubWebOrigin ||
		location.Path != "/login/oauth/authorize" || location.Query().Get("redirect_uri") != principalCallback {
		t.Errorf("%s: POST /auth/github/start: %d to %q, want a redirect to %s/login/oauth/authorize naming the one callback %s", what, start.Code, start.Header().Get("Location"), principalGithubWebOrigin, principalCallback)
	}
}

func isRedirect(code int) bool {
	return code == http.StatusFound || code == http.StatusSeeOther
}

type ordinarySession int

const (
	sessionKept ordinarySession = iota
	sessionEnded
	sessionByRule
)

func (s ordinarySession) statuses() []int {
	switch s {
	case sessionKept:
		return []int{http.StatusForbidden}
	case sessionEnded:
		return []int{http.StatusUnauthorized}
	default:
		return []int{http.StatusUnauthorized, http.StatusForbidden}
	}
}

func requireNoPrincipal(t *testing.T, what string, handler http.Handler, b browser, s ordinarySession) {
	t.Helper()
	allowed := s.statuses()
	for _, path := range []string{"/api/v1/me/github-account", "/api/v2/me/github-account"} {
		if response := ask(handler, http.MethodGet, path, b); !slices.Contains(allowed, response.Code) {
			t.Errorf("%s: GET %s: %d %s, want one of %v: no verified principal", what, path, response.Code, response.Body.String(), allowed)
		}
	}
	start := ask(handler, http.MethodPost, "/auth/github/start", b)
	location := strings.TrimPrefix(start.Header().Get("Location"), principalOrigin)
	if isRedirect(start.Code) && !strings.HasPrefix(location, "/auth/start") || !isRedirect(start.Code) && !slices.Contains(allowed, start.Code) {
		t.Errorf("%s: POST /auth/github/start: %d to %q, want no GitHub authorization: a redirect to a verified sign-in at /auth/start, or one of %v", what, start.Code, start.Header().Get("Location"), allowed)
	}
}

func requireSignedIn(t *testing.T, what string, handler http.Handler, b browser, email string) {
	t.Helper()
	if response := ask(handler, http.MethodGet, "/auth/whoami", b); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"login":"`+email+`"`) {
		t.Errorf("%s: GET /auth/whoami: %d %s, want 200 naming %s", what, response.Code, response.Body.String(), email)
	}
}

const principalEmail = "alice@example.com"

// A session cookie a build that binds no principal minted keeps ordinary Dispatch access and is no
// GitHub principal: the link start asks for a verified sign-in instead of reading the email as one.
func TestALegacySessionCookieAloneIsNoGitHubPrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	legacy := browser{legacySession(t, d, principalEmail, testSigningKey)}
	requireSignedIn(t, "a legacy session cookie", handler, legacy, principalEmail)
	requireNoPrincipal(t, "a legacy session cookie", handler, legacy, sessionKept)
}

// The principal cookie binds the exact session cookie it was issued beside: carried beside another
// browser's session cookie of the same person, it is no principal, and beside its own it is one.
// The process holds a new signing key and the old one, as during a rotation: its own sign-in signs
// the session under the new key, and a session the old key signed for the same person at the same
// generation stays an ordinary session there. The two session cookies therefore differ in their
// bytes in every run, whatever their timestamps; the byte-identical case is the older build's row
// below.
func TestAPrincipalCookieBindsTheExactSessionCookie(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	rotating, err := auth.ParseSigningKeys("principal-rows-new-key principal-rows-old-key")
	if err != nil {
		t.Fatal(err)
	}
	handler := d.process(t, pool, rotating)
	verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	requirePrincipal(t, "the verified browser", handler, verified)
	other := legacySession(t, d, principalEmail, auth.SingleSigningKey("principal-rows-old-key"))
	if other.Value == sessionOf(t, verified).Value {
		t.Fatalf("the old key's session for %s is byte-identical to the new key's, want two distinct sessions", principalEmail)
	}
	requireSignedIn(t, "the old key's session alone", handler, browser{other}, principalEmail)
	borrowed := append(browser{other}, principalCookies(t, handler, verified)...)
	requireSignedIn(t, "another browser's session with the principal cookie", handler, borrowed, principalEmail)
	requireNoPrincipal(t, "another browser's session with the principal cookie", handler, borrowed, sessionKept)
}

// An older build's sign-in of the same address rewrites the people row however it dates it. Even
// one that leaves signed_in_at at the very value it held, beside a byte-identical session cookie
// in the browser, leaves the principal cookie bound to nothing: the principal fails closed, and
// ordinary access stays.
func TestAnOldBuildSignInWithAnUnchangedTimestampLeavesNoPrincipal(t *testing.T) {
	t.Parallel()
	for name, statement := range map[string]string{
		"same timestamp": `update people set signed_in_at = signed_in_at where email = $1`,
		"older SignIn": `insert into people (email, refresh_token, confirmed_at) values ($1, (select refresh_token from people where email = $1), now())
			on conflict (email) do update set signed_in_at = now(), refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newPrincipalDatabase(t)
			pool := signInPool(t, "dispatch-client", "client-secret")
			handler := d.process(t, pool, testSigningKey)
			verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
			requirePrincipal(t, "before the older build's sign-in", handler, verified)
			if _, err := d.database.Pool.Exec(context.Background(), statement, principalEmail); err != nil {
				t.Fatalf("the older build's sign-in: %v", err)
			}
			requireSignedIn(t, "after the older build's sign-in", handler, verified, principalEmail)
			requireNoPrincipal(t, "after the older build's sign-in", handler, verified, sessionKept)
		})
	}
}

// A verified sign-in after an older build's sign-in binds a principal of its own, and the principal
// cookie from before the older build's sign-in stays bound to nothing: it never comes back.
func TestAVerifiedSignInAfterAnOldBuildSignInResurrectsNoOldPrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	before := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	if _, err := d.database.Pool.Exec(context.Background(), `update people set signed_in_at = signed_in_at where email = $1`, principalEmail); err != nil {
		t.Fatal(err)
	}
	after := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	requirePrincipal(t, "the verified sign-in after the older build's", handler, after)
	requireNoPrincipal(t, "the principal from before the older build's sign-in", handler, before, sessionKept)
}

// One subject signed in on two browsers keeps both principals: the second sign-in of the same
// verified account binds the same principal run.
func TestOneSubjectSignedInOnTwoBrowsersKeepsBothPrincipals(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	first := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	second := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	requirePrincipal(t, "the first browser", handler, first)
	requirePrincipal(t, "the second browser", handler, second)
}

// The provider gives Alice's address to another account: a sign-in under another subject with the
// same email binds its own principal, and the first account's principal is bound to nothing, while
// ordinary access by the address is left to the sign-in rule.
func TestAReusedEmailUnderAnotherSubjectEndsTheOldPrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	first := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	reassigned := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-b"))
	requirePrincipal(t, "the account the address was given to", handler, reassigned)
	requireNoPrincipal(t, "the account that held the address before", handler, first, sessionByRule)
}

// The deployment moves to another sign-in issuer that names the same email and the same subject:
// those are another provider's claims, so the principal bound under the first issuer is bound to
// nothing on a process of the second, which binds its own.
func TestAnotherIssuerWithTheSameEmailAndSubjectEndsTheOldPrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	firstPool := signInPool(t, "dispatch-client", "client-secret")
	secondPool := signInPool(t, "dispatch-client", "client-secret")
	first := d.process(t, firstPool, testSigningKey)
	second := d.process(t, secondPool, testSigningKey)
	old := verifiedSignIn(t, first, firstPool, poolPerson(principalEmail, "subject-a"))
	moved := verifiedSignIn(t, second, secondPool, poolPerson(principalEmail, "subject-a"))
	requirePrincipal(t, "the sign-in at the second issuer", second, moved)
	requireNoPrincipal(t, "the principal of the first issuer on the second's process", second, old, sessionByRule)
}

// A rotation adds the new key first and keeps the old one: a principal cookie signed before stays
// a principal on a process holding both keys, and once the old key is dropped neither it nor its
// session cookie is accepted.
func TestASigningKeyRotationKeepsAPrincipalUntilItsKeyIsDropped(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	oldKey := auth.SingleSigningKey("principal-rows-old-key")
	rotating, err := auth.ParseSigningKeys("principal-rows-new-key principal-rows-old-key")
	if err != nil {
		t.Fatal(err)
	}
	signedIn := verifiedSignIn(t, d.process(t, pool, oldKey), pool, poolPerson(principalEmail, "subject-a"))
	requirePrincipal(t, "on a process holding the new key and the old", d.process(t, pool, rotating), signedIn)
	dropped := d.process(t, pool, auth.SingleSigningKey("principal-rows-new-key"))
	requireNoPrincipal(t, "on a process that dropped the old key", dropped, signedIn, sessionEnded)
}

// A principal cookie whose value was changed, and the value of another purpose's signed cookie
// carried under the principal cookie's name, are each no principal.
func TestAPrincipalCookieOfAnotherPurposeOrValueIsRefused(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	binding := principalCookies(t, handler, verified)
	principal, rest := binding[0], binding[1:]
	session := sessionOf(t, verified)
	last := principal.Value[len(principal.Value)-1:]
	flipped := "0"
	if last == "0" {
		flipped = "1"
	}
	tampered := &http.Cookie{Name: principal.Name, Value: principal.Value[:len(principal.Value)-1] + flipped}
	requireNoPrincipal(t, "a principal cookie with a changed value", handler, append(browser{session, tampered}, rest...), sessionKept)
	var state *http.Cookie
	for _, cookie := range startSignIn(t, handler).Result().Cookies() {
		if cookie.Name == "dispatch_oauth_state" {
			state = cookie
		}
	}
	if state == nil {
		t.Fatal("GET /auth/start set no sign-in state cookie")
	}
	otherPurpose := &http.Cookie{Name: principal.Name, Value: state.Value}
	requireNoPrincipal(t, "a sign-in state value under the principal cookie's name", handler, append(browser{session, otherPurpose}, rest...), sessionKept)
	sessionAsPrincipal := &http.Cookie{Name: principal.Name, Value: session.Value}
	requireNoPrincipal(t, "the session cookie's value under the principal cookie's name", handler, append(browser{session, sessionAsPrincipal}, rest...), sessionKept)
}

// Sign-out clears both cookies and ends the principal; a sign-out an older build makes (the
// session generation advanced alone) ends it too, once the entry this process's identity cache
// keeps of the session ends (identity.IdentityCacheTTL), since an older build drops no entry of
// this process, and a legacy session minted afterwards does not revive the old principal cookie.
func TestSignOutEndsThePrincipalOnEveryBuild(t *testing.T) {
	t.Parallel()
	t.Run("this build", func(t *testing.T) {
		t.Parallel()
		d := newPrincipalDatabase(t)
		pool := signInPool(t, "dispatch-client", "client-secret")
		handler := d.process(t, pool, testSigningKey)
		verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
		principals := principalCookies(t, handler, verified)
		out := ask(handler, http.MethodPost, "/auth/logout", verified)
		if out.Code != http.StatusOK {
			t.Fatalf("POST /auth/logout: %d %s", out.Code, out.Body.String())
		}
		cleared := map[string]bool{}
		for _, cookie := range out.Result().Cookies() {
			if cookie.MaxAge < 0 || cookie.Value == "" {
				cleared[cookie.Name] = true
			}
		}
		if !cleared["dsession"] {
			t.Errorf("POST /auth/logout cleared %v, want dsession cleared", cleared)
		}
		for _, principal := range principals {
			if !cleared[principal.Name] {
				t.Errorf("POST /auth/logout cleared %v, want the principal cookie %s cleared too", cleared, principal.Name)
			}
		}
		requireNoPrincipal(t, "the browser's cookies kept past its sign-out", handler, verified, sessionEnded)
	})
	t.Run("an older build", func(t *testing.T) {
		t.Parallel()
		d := newPrincipalDatabase(t)
		pool := signInPool(t, "dispatch-client", "client-secret")
		entries := clocktest.New(time.Now())
		handler := d.processOn(t, pool, testSigningKey, identity.NewCache(entries))
		verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
		principals := principalCookies(t, handler, verified)
		if err := d.sessions.RevokeSessions(context.Background(), principalEmail); err != nil {
			t.Fatal(err)
		}
		entries.Advance(identity.IdentityCacheTTL)
		requireNoPrincipal(t, "the cookies of a session an older build signed out", handler, verified, sessionEnded)
		revived := append(browser{legacySession(t, d, principalEmail, testSigningKey)}, principals...)
		requireSignedIn(t, "a legacy session minted after the older build's sign-out", handler, revived, principalEmail)
		requireNoPrincipal(t, "the old principal cookie beside a legacy session minted after", handler, revived, sessionKept)
	})
}

// Two sign-ins of one address under two subjects that finish at once leave exactly one principal:
// whichever the database ordered last binds, and the other's cookie is bound to nothing.
func TestConcurrentSignInsUnderTwoSubjectsLeaveOnePrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	type pending struct {
		code, state string
		cookies     []*http.Cookie
	}
	var started []pending
	for _, subject := range []string{"subject-a", "subject-b"} {
		pool.SignInAs(poolPerson(principalEmail, subject))
		start := startSignIn(t, handler)
		code, state := pool.Authorize(t, start.Header().Get("Location"))
		started = append(started, pending{code: code, cookies: start.Result().Cookies(), state: state})
	}
	browsers := make([]browser, len(started))
	var wg sync.WaitGroup
	for index, each := range started {
		wg.Add(1)
		go func() {
			defer wg.Done()
			callback := httptest.NewRequest(http.MethodGet, principalOrigin+"/auth/callback?code="+url.QueryEscape(each.code)+"&state="+url.QueryEscape(each.state), nil)
			for _, cookie := range each.cookies {
				callback.AddCookie(cookie)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, callback)
			if response.Code == http.StatusFound {
				browsers[index] = heldCookies(response)
			}
		}()
	}
	wg.Wait()
	principals := 0
	for _, held := range browsers {
		if held != nil && ask(handler, http.MethodGet, "/api/v1/me/github-account", held).Code == http.StatusOK {
			principals++
		}
	}
	if principals != 1 {
		t.Fatalf("two concurrent sign-ins of %s under two subjects left %d verified principals, want exactly one", principalEmail, principals)
	}
}
