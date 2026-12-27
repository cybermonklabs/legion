package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mainProbeMembershipRead fails, once armed for a person, every read of that person's people row
// that carries the confirmation's age (now() - confirmed_at): the membership read the browser
// sign-in makes (identity.Membership.Confirm). At INFRA-4143-s1 that read also carries the hold
// (held_since > signed_in_at), and the held walk fails it there (unreadableHoldRead).
type mainProbeMembershipRead struct {
	person atomic.Value
	failed atomic.Int64
}

func (f *mainProbeMembershipRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	person, _ := f.person.Load().(string)
	if person == "" || !strings.Contains(data.SQL, "now() - confirmed_at") {
		return ctx
	}
	for _, arg := range data.Args {
		if value, ok := arg.(string); ok && value == person {
			f.failed.Add(1)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			return cancelled
		}
	}
	return ctx
}

func (*mainProbeMembershipRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// PROBE ONLY, never merged: what main answers a browser's cookie whose person's row cannot be
// read, beside main 2519b11e's run of the same probe. The probe fails the read the cookie's sign-in
// makes of the row, which here carries the hold too. It logs the answers and asserts only
// that the probe works: a confirmed person's cookie answers 200, and the failing read was made.
func TestMainProbeACookieWhoseMembershipCannotBeRead(t *testing.T) {
	const confirmed, unreadable, sealed = "confirmed@example.com", "unreadable@example.com", "sealed@example.com"
	ctx := t.Context()
	read := &mainProbeMembershipRead{}
	database := storetest.TracedStore(t, storetest.Open(t), read)
	cache := identity.NewCache(clocktest.New(time.Now()))
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	membership := &identity.Membership{People: people, Sessions: sessions, Rule: identity.DomainRule{Domain: "example.com"}, Cache: cache}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:         database,
		identity:      identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership, Cache: cache},
		identityCache: cache,
	})
	cookies := map[string]*http.Cookie{}
	for _, person := range []string{confirmed, unreadable, sealed} {
		if _, err := people.SignInSubject(ctx, person, "g-"+person, "refresh-"+person, "", "example.com", nil); err != nil {
			t.Fatalf("sign %s in: %v", person, err)
		}
		generation, err := sessions.EnsureSession(ctx, person)
		if err != nil {
			t.Fatalf("open a session of %s: %v", person, err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
		if err != nil {
			t.Fatalf("read the session cookie of %s: %v", person, err)
		}
		cookies[person] = cookie
	}
	if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, unreadable); err != nil {
		t.Fatalf("date the confirmation of %s two hours back: %v", unreadable, err)
	}
	if _, err := database.Pool.Exec(ctx, `update people set refresh_token = 'sealed', confirmed_at = now() - '2 hours'::interval where email = $1`, sealed); err != nil {
		t.Fatalf("date the confirmation of %s two hours back: %v", sealed, err)
	}
	served.deps.IdentityCache.ForgetLogin(sealed)
	read.person.Store(unreadable)

	var keys atomic.Int64
	ask := func(person, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var payload any
		if body != "" {
			payload = json.RawMessage(body)
		}
		request := brokerRequest(t, method, path, payload, "", "")
		request.AddCookie(cookies[person])
		if method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("main-probe-%d", keys.Add(1)))
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the cookie of %s on %s %s to answer", person, method, path), answered)
	}
	if response := ask(confirmed, http.MethodGet, "/api/v2/me", ""); response.Code != http.StatusOK {
		t.Fatalf("control: the cookie of %s, confirmed now, on GET /api/v2/me answered %d %s, want 200", confirmed, response.Code, response.Body.String())
	}
	t.Logf("S1 317dc865 control: the cookie of %s, confirmed now: GET /api/v2/me 200", confirmed)
	for _, person := range []struct{ email, setup string }{
		{unreadable, "confirmation two hours old, and the read of the row fails (the held walk's setup)"},
		{sealed, "refresh_token 'sealed', confirmation two hours old, cache forgotten (TestATokenWhoseHoldCannotBeReadIsRefusedUnavailable's setup)"},
	} {
		for _, route := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v2/me", ""},
			{http.MethodGet, "/api/v2/me/push", ""},
			{http.MethodDelete, "/api/v2/me/push-subscriptions/x", ""},
			{http.MethodPost, "/api/v2/me/agent-tokens", `{"name":"held walk","scopes":["person"]}`},
		} {
			response := ask(person.email, route.method, route.path, route.body)
			body := strings.TrimSpace(response.Body.String())
			if len(body) > 200 {
				body = body[:200] + "..."
			}
			t.Logf("S1 317dc865: the cookie of %s (%s): %s %s answered %d %s", person.email, person.setup, route.method, route.path, response.Code, body)
		}
	}
	if read.failed.Load() == 0 {
		t.Fatalf("control: no read of %s's row failed, so the probe did not make the read fail", unreadable)
	}
}
