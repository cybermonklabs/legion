package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person whose only access that outlives the browser is a Kubernetes account BROKER_POD_OPERATORS
// maps to them: the account, the service it logs in as, and the person.
const (
	rigPat           = "pat@example.com"
	rigPatPodAccount = "system:serviceaccount:people:pat"
	rigPatPodService = "person-pat"
)

// signOutBrokerWait is how long the broker holds its answer to a sign-out while the person signs
// in again: long enough for that sign-in to commit, and within the client's 5 s, so the sign-out
// gets the answer and tries its write.
const signOutBrokerWait = 2 * time.Second

// Ada signs out while she holds a live dsp_ token: her old cookie answers 401 and no request with
// it sets a session, her dsp_ token still answers 200, and Dispatch keeps her refresh token
// without asking the broker. Once Google refuses her and her confirmation is past the hour, her
// dsp_ token answers 401 MEMBERSHIP_HELD. Bob signs out holding nothing: the broker, asked, counts
// nothing, and his row keeps no refresh token. Carol signs out holding only a machine login, which
// the broker counts, and keeps her token. Bob signs in again and signs out while the broker is
// stopped: his token is kept. He signs in again, and signs in once more while the broker holds its
// answer to his next sign-out: that sign-in keeps its own token, and the row is not signed out.
func TestASignedOutPersonIsHeldWhenGoogleRefusesThem(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{})

	ada := r.signIn(rigAda)
	r.mintPersonalToken(ada)
	r.signOut(ada)
	r.expectRow(rigAda, "ada signed out holding a dsp_ token", true)
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/auth/whoami"},
		{http.MethodGet, "/api/v1/whoami"},
		{http.MethodPost, "/api/v1/me/agent-tokens"},
	} {
		if response := r.oldCookie(ada, request.method, request.path); response.Code != http.StatusUnauthorized || sessionCookieSet(response) {
			t.Errorf("ada's cookie from before her sign-out at %s %s: %d %s, session cookie set %t; want 401 and no session", request.method, request.path, response.Code, clipped(response.Body.String()), sessionCookieSet(response))
		}
	}
	if answer := r.personalTokenGet(ada, "/api/v1/whoami"); answer.status != http.StatusOK {
		t.Errorf("ada's dsp_ token after her sign-out: %s, want 200: a sign-out changes nothing the person holds", answer)
	}
	if asked := r.personAccessAsks(rigAda); asked != 0 {
		t.Errorf("ada's sign-out asked the broker about her %d times, want none: her dsp_ token answers", asked)
	}
	r.google.RefuseRefreshOf(rigAda)
	// Dated back in SQL, not with setConfirmationAge, which fails the test at once when the row
	// holds no token: a sign-out that forgot ada's token must fail at the token's answer below.
	if _, err := r.people.pool.Exec(testwait.Context(t), `update people set confirmed_at = now() - interval '2 hours' where email = $1 and confirmed_at is not null`, rigAda); err != nil {
		t.Fatalf("date ada's confirmation two hours back: %v", err)
	}
	if answer := r.personalTokenGet(ada, "/api/v1/whoami"); answer.status != http.StatusUnauthorized || answer.code != "MEMBERSHIP_HELD" {
		t.Errorf("ada's dsp_ token once Google refused her, signed out, past the hour: %s, want 401 MEMBERSHIP_HELD", answer)
	}

	bob := r.signIn(rigBob)
	r.signOut(bob)
	r.expectRow(rigBob, "bob signed out holding nothing", false)
	if asked := r.personAccessAsks(rigBob); asked != 1 {
		t.Errorf("bob's sign-out asked the broker about him %d times, want once", asked)
	}

	carol := r.signIn(rigCarol)
	r.mintMachineLogin(carol)
	r.signOut(carol)
	r.expectRow(rigCarol, "carol signed out holding only a machine login", true)

	bob = r.signIn(rigBob)
	r.stopBroker(true)
	r.signOut(bob)
	r.stopBroker(false)
	r.expectRow(rigBob, "bob signed out while the broker was stopped", true)

	bob = r.signIn(rigBob)
	asksBefore := r.personAccessAsks(rigBob)
	r.slowBroker(signOutBrokerWait)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- r.postSignOut(bob) }()
	early := testwait.Until(t, "bob's sign-out to ask the broker about him, or to answer", func() (*httptest.ResponseRecorder, bool) {
		select {
		case response := <-answered:
			return response, true
		default:
		}
		return nil, r.personAccessAsks(rigBob) > asksBefore
	})
	if early != nil {
		t.Fatalf("bob's sign-out answered %d %s without asking the broker about him, want it to ask", early.Code, early.Body.String())
	}
	r.signIn(rigBob)
	select {
	case response := <-answered:
		t.Fatalf("bob's sign-out answered %d before his sign-in during its ask committed, so the row shows nothing of that sign-in", response.Code)
	default:
	}
	signedIn := r.membership(rigBob)
	if response := <-answered; response.Code != http.StatusOK {
		t.Fatalf("bob's sign-out while the broker held its answer: %d %s, want 200", response.Code, response.Body.String())
	}
	r.slowBroker(0)
	if got := r.membership(rigBob); got.RefreshToken == "" || got.RefreshToken != signedIn.RefreshToken || got.SignedOut {
		t.Errorf("bob signed in while the broker held its answer to his sign-out: his row holds refresh token %t (the sign-in's own: %t), signed out %t; want the sign-in's own token, not signed out", got.RefreshToken != "", got.RefreshToken == signedIn.RefreshToken, got.SignedOut)
	}
}

// Pat's only access that outlives the browser is a Kubernetes account BROKER_POD_OPERATORS maps to
// him, with no pod of it logged in: his sign-out keeps his refresh token, since the broker counts
// the mapping. Bob, whom no account maps, has his token forgotten at the same broker.
func TestSignOutKeepsTheTokenOfAPersonAPodAccountIsMappedTo(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{broker: []ciphertest.Option{ciphertest.WithPersonPod(rigPatPodAccount, rigPatPodService, rigPat)}})

	pat := r.signIn(rigPat)
	r.signOut(pat)
	r.expectRow(rigPat, "pat signed out, a pod account mapped to him", true)

	bob := r.signIn(rigBob)
	r.signOut(bob)
	r.expectRow(rigBob, "bob signed out, no pod account mapped to him", false)

	if asks := r.brokerFront.asks(); !slices.ContainsFunc(asks, func(ask brokerAsk) bool {
		return ask.path == "/v1/person-access" && ask.person == rigPat
	}) {
		t.Errorf("the broker's front recorded %+v, want Dispatch's ask about pat", asks)
	}
}

// postSignOut posts /auth/logout with p's cookie, as Dispatch's Sign out does.
func (r *credentialsRig) postSignOut(p *rigPerson) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, rigOrigin+"/auth/logout", nil)
	request.Header.Set("Origin", rigOrigin)
	request.AddCookie(p.cookie)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

// signOut signs p out and fails the test unless the sign-out answers 200.
func (r *credentialsRig) signOut(p *rigPerson) {
	r.t.Helper()
	if response := r.postSignOut(p); response.Code != http.StatusOK {
		r.t.Fatalf("POST /auth/logout as %s: %d %s, want 200", p.email, response.Code, response.Body.String())
	}
}

// oldCookie answers method path at Dispatch with p's cookie, from Dispatch's own page.
func (r *credentialsRig) oldCookie(p *rigPerson, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, rigOrigin+path, strings.NewReader(`{"name":"after the sign-out"}`))
	request.Header.Set("Origin", rigOrigin)
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(p.cookie)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

// membership reads email's people row.
func (r *credentialsRig) membership(email string) auth.PersonMembership {
	r.t.Helper()
	membership, _, err := r.people.Membership(context.Background(), email)
	if err != nil {
		r.t.Fatalf("read the people row of %s: %v", email, err)
	}
	return membership
}

// expectRow checks email's row after what: with kept, a refresh token kept and the row signed
// out; without, no refresh token and the row not signed out.
func (r *credentialsRig) expectRow(email, what string, kept bool) {
	r.t.Helper()
	got := r.membership(email)
	if (got.RefreshToken != "") != kept || got.SignedOut != kept {
		r.t.Errorf("%s: %s's row holds a refresh token %t, signed out %t; want %t and %t", what, email, got.RefreshToken != "", got.SignedOut, kept, kept)
	}
}

// personAccessAsks counts Dispatch's asks of the broker's GET /v1/person-access about email.
func (r *credentialsRig) personAccessAsks(email string) int {
	count := 0
	for _, ask := range r.brokerFront.asks() {
		if ask.path == "/v1/person-access" && ask.person == email {
			count++
		}
	}
	return count
}
