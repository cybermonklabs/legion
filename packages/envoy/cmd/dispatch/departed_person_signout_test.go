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

const (
	rigPat           = "pat@example.com"
	rigPatPodAccount = "system:serviceaccount:people:pat"
	rigPatPodService = "person-pat"
)

const signOutBrokerWait = 2 * time.Second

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
	if _, err := r.people.pool.Exec(testwait.Context(t), `update people set confirmed_at = now() - interval '2 hours' where email = $1 and confirmed_at is not null`, rigAda); err != nil {
		t.Fatalf("date ada's confirmation two hours back: %v", err)
	}
	r.identityCache.ForgetLogin(rigAda)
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

func (r *credentialsRig) postSignOut(p *rigPerson) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, rigOrigin+"/auth/logout", nil)
	request.Header.Set("Origin", rigOrigin)
	request.AddCookie(p.cookie)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

func (r *credentialsRig) signOut(p *rigPerson) {
	r.t.Helper()
	if response := r.postSignOut(p); response.Code != http.StatusOK {
		r.t.Fatalf("POST /auth/logout as %s: %d %s, want 200", p.email, response.Code, response.Body.String())
	}
}

func (r *credentialsRig) oldCookie(p *rigPerson, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, rigOrigin+path, strings.NewReader(`{"name":"after the sign-out"}`))
	request.Header.Set("Origin", rigOrigin)
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(p.cookie)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response
}

func (r *credentialsRig) membership(email string) auth.PersonMembership {
	r.t.Helper()
	membership, _, err := r.people.Membership(context.Background(), email)
	if err != nil {
		r.t.Fatalf("read the people row of %s: %v", email, err)
	}
	return membership
}

func (r *credentialsRig) expectRow(email, what string, kept bool) {
	r.t.Helper()
	got := r.membership(email)
	if (got.RefreshToken != "") != kept || got.SignedOut != kept {
		r.t.Errorf("%s: %s's row holds a refresh token %t, signed out %t; want %t and %t", what, email, got.RefreshToken != "", got.SignedOut, kept, kept)
	}
}

func (r *credentialsRig) personAccessAsks(email string) int {
	count := 0
	for _, ask := range r.brokerFront.asks() {
		if ask.path == "/v1/person-access" && ask.person == email {
			count++
		}
	}
	return count
}
