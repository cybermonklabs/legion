package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write whose caller's membership confirmation has lapsed, and whose refresh the sign-in issuer
// refuses, is answered 401 and ends the person's sessions while every slot of the write limit is
// held. The refresh is one flight for every request that finds the confirmation lapsed
// (identity.Membership.Confirm), so it is the server's own work: it takes the starter's mark and
// write limiter off where it starts, and the end of the sign-in it writes under the domain rule
// (peoplestore.PgPeopleStore.EndSubject) takes no slot. A flight that kept the starter's limiter
// would wait for a slot until the request's wait bound (docs.WriteWaitBound) and answer the caller
// 503 SERVICE_BUSY, with the person still signed in.
func TestACallerWhoseIdentityRefreshesWhileEveryWriteSlotIsHeldIsAnswered401(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const email, subject = "alice@d.example", "google-subject"
	rule := identity.DomainRule{Domain: "d.example"}
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(documentSocketSigningKey(t), "dispatch-client", "dispatch-secret")
	// 400 invalid_grant is the issuer refusing the refresh token (oidc.ErrGrantRefused).
	issuer.FailToken(http.StatusBadRequest, "invalid_grant")

	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	if err := rule.WriteSignIn(ctx, people, email, subject, "refresh-token", ""); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	generation, err := sessions.EnsureSession(ctx, email)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(email, generation, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, email); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: identity.CookieIdentity{
		SigningKey: testSigningKey,
		Sessions:   sessions,
		Membership: &identity.Membership{
			People:   people,
			Sessions: sessions,
			SignIn:   oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", rule.Domain),
			Rule:     rule,
		},
	}})
	slots := served.writes.semaphore()
	if !slots.TryAcquire(apiWriteLimit) {
		t.Fatalf("the test could not hold all %d slots of the write limit", apiWriteLimit)
	}
	testcleanup.Add(t, func() { slots.Release(apiWriteLimit) })

	type answer struct {
		code int
		body string
		took time.Duration
	}
	answered := make(chan answer, 1)
	go func() {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/projects", strings.NewReader(`{"key":"TEST","name":"Test"}`))
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		started := time.Now()
		handler.ServeHTTP(response, request)
		answered <- answer{code: response.Code, body: response.Body.String(), took: time.Since(started)}
	}()
	got := testwait.Receive(t, "the answer to a write whose caller's refresh the issuer refuses while every write slot is held", answered)
	t.Logf("with every write slot held, the write whose caller's refresh the issuer refused was answered %d after %s",
		got.code, got.took.Round(time.Millisecond))
	if got.code != http.StatusUnauthorized {
		t.Fatalf("a write whose caller's refresh the issuer refused, every write slot held, was answered %d %s after %s, want 401",
			got.code, strings.TrimSpace(got.body), got.took.Round(time.Millisecond))
	}
	// The flight waits for no slot, so the answer comes long before the request's wait bound.
	if prompt := docs.WriteWaitBound / 3; got.took > prompt {
		t.Fatalf("the 401 came %s after the request, want it within %s, well inside the %s a wait for a slot is bounded by",
			got.took.Round(time.Millisecond), prompt, docs.WriteWaitBound)
	}
	if refreshes := issuer.Refreshes(); refreshes != 1 {
		t.Fatalf("the issuer was asked for %d refreshes, want the one it refused", refreshes)
	}
	if current, _, err := sessions.CurrentSessionGeneration(ctx, email); err != nil || current != generation+1 {
		t.Fatalf("session generation after the refused refresh = %d (%v), want %d: the person's sessions were not ended", current, err, generation+1)
	}
	if membership, _, err := people.Membership(ctx, email); err != nil || membership.RefreshToken != "" || membership.Subject != subject {
		t.Fatalf("membership after the refused refresh: refresh token kept %t, subject %q (%v); want the token forgotten and %q kept",
			membership.RefreshToken != "", membership.Subject, err, subject)
	}
}
