package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireHoldDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the tests of a held person's credentials need a disposable test database server")
	}
}

func holdPerson(t *testing.T, database *store.Store, email, earlier string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update people set held_since = clock_timestamp(), held_earlier_sub = nullif($2, '')
		where email = $1
	`, email, earlier)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %v (%d rows)", email, err, tag.RowsAffected())
	}
}

func releasePerson(t *testing.T, database *store.Store, email string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update people set held_since = null, held_earlier_sub = null where email = $1`, email); err != nil {
		t.Fatalf("release %s: %v", email, err)
	}
}

func requireHeldRefusal(t *testing.T, response *httptest.ResponseRecorder, what string) refusalAnswer {
	t.Helper()
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("%s = %d %s, want 401 MEMBERSHIP_HELD", what, response.Code, response.Body.String())
	}
	refusal := decodeBody[refusalAnswer](t, response)
	if refusal.Code != "MEMBERSHIP_HELD" {
		t.Fatalf("%s = 401 %s, want MEMBERSHIP_HELD", what, response.Body.String())
	}
	return refusal
}

const holdDomainOfTheseTests = "other.example"

type googleHold struct {
	t          *testing.T
	database   *store.Store
	people     *peoplestore.PgPeopleStore
	sessions   *peoplestore.PgSessionStore
	google     *oidctest.Issuer
	flow       *oidc.CodeFlow
	rule       identity.DomainRule
	membership *identity.Membership
}

const googleHoldRedirect = "https://dispatch.example/auth/callback"

func newGoogleHold(t *testing.T) *googleHold {
	t.Helper()
	requireHoldDatabase(t)
	database := storetest.Open(t)
	google := oidctest.New(t)
	google.EnableCodeFlow(google.PublishKey(t, "signing-key"), "dispatch-client", "dispatch-secret", googleHoldRedirect)
	flow := oidc.NewCodeFlow(google.URL(), "dispatch-client", "dispatch-secret", holdDomainOfTheseTests, oidc.WithWaitArm(testwait.BoundArm(t)))
	hold := &googleHold{
		t:        t,
		database: database,
		people:   peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
		sessions: peoplestore.NewPgSessionStore(database.Pool),
		google:   google,
		flow:     flow,
		rule:     identity.DomainRule{Domain: holdDomainOfTheseTests},
	}
	hold.membership = &identity.Membership{People: hold.people, SignIn: flow, Rule: hold.rule}
	return hold
}

func (h *googleHold) signIn(email, subject string) {
	h.t.Helper()
	ctx := context.Background()
	h.google.SignInAs(map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": holdDomainOfTheseTests})
	authURL, err := h.flow.AuthURL(ctx, googleHoldRedirect, "state", "nonce")
	if err != nil {
		h.t.Fatalf("AuthURL: %v", err)
	}
	code, _ := h.google.Authorize(h.t, authURL)
	session, err := h.flow.Exchange(ctx, googleHoldRedirect, code, "nonce")
	if err != nil {
		h.t.Fatalf("Exchange: %v", err)
	}
	person, err := h.rule.Person(session.Claims)
	if err != nil {
		h.t.Fatalf("the rule refused the sign-in of %s: %v", email, err)
	}
	if err := h.rule.WriteSignIn(ctx, h.people, person, h.rule.Subject(session.Claims), session.RefreshToken, session.Claims.Name, session.Claims.HostedDomain, nil); err != nil {
		h.t.Fatalf("record the sign-in of %s: %v", email, err)
	}
}

func (h *googleHold) confirmedAgo(email string, age time.Duration) {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
		h.t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
	}
}

func (h *googleHold) recordsAHold(email string) bool {
	h.t.Helper()
	var held bool
	if err := h.database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = $1`, email).Scan(&held); err != nil {
		h.t.Fatalf("read the hold of %s: %v", email, err)
	}
	return held
}

func TestAPersonalTokenOfASpelledOwnerIsHeld(t *testing.T) {
	const erin, bob = "erin@" + holdDomainOfTheseTests, "bob@" + holdDomainOfTheseTests
	for _, owner := range []string{"Erin@Other.Example", "  erin@other.example  "} {
		t.Run("an owner stored as "+strconv.Quote(owner), func(t *testing.T) {
			hold := newGoogleHold(t)
			handler, _, _ := newTestServer(t, testServerOptions{store: hold.database, standing: hold.membership})
			hold.signIn(erin, "g-erin")
			hold.signIn(bob, "g-bob")
			erinsToken := personalTokenOwnedBy(t, hold.database, owner, model.ScopePerson)
			bobsToken := personalTokenOwnedBy(t, hold.database, "Bob@Other.Example", model.ScopePerson)
			hold.google.RefuseRefreshOf(erin)
			hold.confirmedAgo(erin, 2*time.Hour)
			hold.confirmedAgo(bob, 2*time.Hour)

			if response := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, bobsToken); response.Code != http.StatusOK {
				t.Fatalf("bob's token, owner spelled Bob@Other.Example, whom Google confirms: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
			}
			requireHeldRefusal(t, agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, erinsToken),
				"erin's token, owner stored as "+strconv.Quote(owner)+", at its first request after Google refused her: GET /api/v1/whoami")
			if !hold.recordsAHold(erin) {
				t.Fatalf("erin's row records no hold after her token's request was refused: the refusal did not come from the refresh it made")
			}
		})
	}
}

func TestAHoldDropsCachedCredentialsOnTheWritingProcess(t *testing.T) {
	hold := newGoogleHold(t)
	const person = "ada@" + holdDomainOfTheseTests
	hold.signIn(person, "g-ada")
	token := personalTokenOwnedBy(t, hold.database, person, model.ScopePerson)
	generation, err := hold.sessions.EnsureSession(t.Context(), person)
	if err != nil {
		t.Fatalf("ensure the signed-in generation: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(person, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Now())
	first, second := identity.NewCache(fake), identity.NewCache(fake)
	hold.membership.Cache = first
	build := func(cache *identity.Cache) (http.Handler, identity.CookieIdentity) {
		membership := &identity.Membership{
			People: hold.people, SignIn: hold.flow, Rule: hold.rule, Cache: cache,
		}
		handler, _, _ := newTestServer(t, testServerOptions{store: hold.database, standing: membership, identityCache: cache})
		return handler, identity.CookieIdentity{SigningKey: testSigningKey, Sessions: hold.sessions, Membership: membership, Cache: cache}
	}
	writer, writerCookie := build(first)
	reader, readerCookie := build(second)
	askToken := func(server http.Handler) *httptest.ResponseRecorder {
		return agentRequest(t, server, http.MethodGet, "/api/v1/whoami", nil, token)
	}
	askCookie := func(browser identity.CookieIdentity) (string, error) {
		r := httptest.NewRequest(http.MethodGet, "https://dispatch.example/", nil)
		r.AddCookie(cookie)
		return browser.Login(r)
	}
	requireLive := func(what string, server http.Handler, browser identity.CookieIdentity) {
		t.Helper()
		if response := askToken(server); response.Code != http.StatusOK {
			t.Fatalf("%s token = %d %s, want 200", what, response.Code, response.Body.String())
		}
		if who, err := askCookie(browser); err != nil || who != person {
			t.Fatalf("%s cookie = %q, %v, want %s", what, who, err, person)
		}
	}
	requireRefused := func(what string, server http.Handler, browser identity.CookieIdentity) {
		t.Helper()
		requireHeldRefusal(t, askToken(server), what+" personal token")
		if who, err := askCookie(browser); !errors.Is(err, identity.ErrNoIdentity) || who != "" {
			t.Fatalf("%s cookie = %q, %v, want no identity", what, who, err)
		}
	}
	requireLive("first process before the hold", writer, writerCookie)
	requireLive("second process before the hold", reader, readerCookie)
	hold.google.RefuseRefreshOf(person)
	hold.confirmedAgo(person, 2*identity.MembershipMaxAge)
	if _, err := hold.membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.recordsAHold(person) {
		t.Fatalf("refresh did not commit the hold: %v", err)
	}
	requireRefused("writing process immediately after the hold", writer, writerCookie)
	fake.Advance(identity.IdentityCacheTTL - time.Nanosecond)
	requireLive("second process just before its entries expire", reader, readerCookie)
	fake.Advance(time.Nanosecond)
	requireRefused("second process at the cache deadline", reader, readerCookie)
	requireRefused("second process reusing its refreshed held entry", reader, readerCookie)
}

func TestBrokerHoldCacheAndLockedWrite(t *testing.T) {
	hold := newGoogleHold(t)
	const person = "ada@" + holdDomainOfTheseTests
	const token = "adas-broker-token-with-a-cached-hold"
	hold.signIn(person, "g-ada")
	fake := clocktest.New(time.Now())
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	answer := liveNamedTokenAt(caller.jkt, fake.Now())
	answer.Person = person
	broker.Says(token, answer)
	build := func(cache *identity.Cache) *server {
		return &server{Server: &core.Server{Deps: core.Deps{
			Store: hold.database, IdentityCache: cache, Clock: fake,
			IdentityDeps: core.IdentityDeps{Standing: hold.membership, People: hold.people,
				BrokerTokens: stubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now })(hold.database)},
		}}}
	}
	hold.membership.Cache = identity.NewCache(fake)
	writer, reader := build(hold.membership.Cache), build(identity.NewCache(fake))
	check := func(server *server) error {
		request := caller.presenting(t, http.MethodGet, "/ws/live", token, nil).WithContext(t.Context())
		return server.brokerTokenStillLive(request)
	}
	requireHeld := func(what string, err error) {
		t.Helper()
		var refused *apicode.Refused
		if !errors.As(err, &refused) || refused.Code != apicode.MembershipHeld {
			t.Fatalf("%s: %v, want MEMBERSHIP_HELD", what, err)
		}
	}
	for _, process := range []*server{writer, reader} {
		if err := check(process); err != nil {
			t.Fatalf("warm both broker hold entries: %v", err)
		}
	}
	relay := caller.presenting(t, http.MethodPost, "/api/v1/credential-requests/rec1/approve", token, nil).WithContext(t.Context())
	relay = withAdmittedCaller(t, reader, relay)
	hold.google.RefuseRefreshOf(person)
	hold.confirmedAgo(person, 2*identity.MembershipMaxAge)
	if _, err := hold.membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.recordsAHold(person) {
		t.Fatalf("refresh did not commit the hold: %v", err)
	}
	requireHeld("writing process's first broker socket check after the hold", check(writer))
	if err := check(reader); err != nil {
		t.Fatalf("second process with an unexpired broker hold entry: %v, want still live", err)
	}
	write, err := reader.beginPersonCredentialWrite(relay, model.BrowserActor(person), nil, "", true)
	if err == nil {
		write.close()
	}
	requireHeld("second process's transaction-locked relay with a warm broker entry", err)
	fake.Advance(identity.IdentityCacheTTL - time.Nanosecond)
	if err := check(reader); err != nil {
		t.Fatalf("second process's broker socket check just before the cache deadline: %v, want still live", err)
	}
	fake.Advance(time.Nanosecond)
	requireHeld("second process's broker socket check at the cache deadline", check(reader))
}

func TestARuleThatHoldsNobodyLeavesARecordedHoldUnread(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	for _, rule := range []struct {
		name string
		rule identity.SignInRule
		held bool
	}{
		{"the sign-in pool's rule", identity.GroupRule{Group: "dispatch-members"}, false},
		{"the Google rule", identity.DomainRule{Domain: holdDomainOfTheseTests}, true},
	} {
		t.Run(rule.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
			membership := &identity.Membership{People: people, Rule: rule.rule}
			handler, _, _ := newTestServer(t, testServerOptions{store: database, standing: membership})
			token := personalTokenOwnedBy(t, database, "alice", model.ScopePerson)
			holdPerson(t, database, "alice", "")
			response := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
			if !rule.held {
				if response.Code != http.StatusOK {
					t.Fatalf("alice's token under %s, her row recording a hold: GET /api/v1/whoami = %d %s, want 200", rule.name, response.Code, response.Body.String())
				}
				return
			}
			requireHeldRefusal(t, response, "alice's token under "+rule.name+", her row recording a hold: GET /api/v1/whoami")
		})
	}
}

func TestATokenWhoseHoldCannotBeReadIsRefusedUnavailable(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{standing: standingAnswers{}})
	token := personalTokenOwnedBy(t, database, "alice", model.ScopePerson)
	confirm := func(age string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update people set refresh_token = 'sealed', confirmed_at = now() - $2::interval where email = $1
		`, "alice", age); err != nil {
			t.Fatalf("date alice's confirmation %s back: %v", age, err)
		}
		served.Deps.IdentityCache.ForgetLogin("alice")
	}

	confirm("2 hours")
	response := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
	if response.Code != http.StatusServiceUnavailable || decodeBody[refusalAnswer](t, response).Code != "IDENTITY_UNAVAILABLE" {
		t.Fatalf("alice's token, her confirmation two hours old and Standing unable to answer: GET /api/v1/whoami = %d %s, want 503 IDENTITY_UNAVAILABLE", response.Code, response.Body.String())
	}
	confirm("0 seconds")
	if response := agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token); response.Code != http.StatusOK {
		t.Fatalf("alice's token, confirmed now, which the row decides without Standing: GET /api/v1/whoami = %d %s, want 200", response.Code, response.Body.String())
	}
}

func TestARefusedPersonalTokenRecordsNoUseUntilAdmitted(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	for _, row := range []struct {
		name   string
		cached bool
	}{
		{"recorded hold released at sign-in", false},
		{"standing released on a cache hit", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const person = "alice"
			standing := standingAnswers{person: {Held: true}}
			cache := identity.NewCache(clocktest.New(time.Now()))
			handler, database, _ := newTestServer(t, testServerOptions{standing: standing, identityCache: cache})
			token := personalTokenOwnedBy(t, database, person, model.ScopePerson)
			hash := sha256.Sum256([]byte(token))
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, `insert into people (email, signed_in_at) values ($1, now() - interval '3 hours')
				on conflict (email) do update set signed_in_at = excluded.signed_in_at`, person); err != nil {
				t.Fatal(err)
			}
			if row.cached {
				if _, err := database.Pool.Exec(ctx, `update people set refresh_token = 'sealed',
					confirmed_at = now() - interval '2 hours' where email = $1`, person); err != nil {
					t.Fatal(err)
				}
			} else {
				holdPerson(t, database, person, "")
			}
			used := func() *time.Time {
				t.Helper()
				var at *time.Time
				if err := database.Pool.QueryRow(ctx, `select last_used_at from agent_tokens where token_hash = $1`, hash[:]).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			get := func() *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, token)
			}
			if at := used(); at != nil {
				t.Fatalf("the newly minted token was already used at %v", at)
			}
			requireHeldRefusal(t, get(), "the never-used token during the hold")
			if at := used(); at != nil {
				t.Fatalf("the refused request wrote last_used_at %v, want null", at)
			}
			if row.cached {
				if _, kept := cache.Token(hash); !kept {
					t.Fatal("the refused request left no cached token for the release check")
				}
				standing[person] = identity.Standing{}
			} else {
				releasePerson(t, database, person)
				cache.ForgetLogin(person)
			}
			if got := get(); got.Code != http.StatusOK {
				t.Fatalf("the same token after release: %d %s, want 200", got.Code, got.Body)
			}
			first := used()
			if first == nil {
				t.Fatal("the first admitted request after release wrote no last_used_at")
			}
			if got := get(); got.Code != http.StatusOK {
				t.Fatalf("the next admitted request: %d %s, want 200", got.Code, got.Body)
			}
			if at := used(); at == nil || !at.Equal(*first) {
				t.Fatalf("the next admitted request changed last_used_at from %v to %v inside one minute", first, at)
			}
		})
	}
}

type decisionRoute struct {
	name, method, path, body, relayed string
}

var decisionRoutes = []decisionRoute{
	{"the v1 approve", http.MethodPost, "/api/v1/credential-requests/rec1/approve", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v1 deny", http.MethodPost, "/api/v1/credential-requests/rec1/deny", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
	{"the v2 state approved", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"approved","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v2 state denied", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"denied","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
}

func decideWhileTheBodyArrives(t *testing.T, handler http.Handler, request *http.Request, body string, during func()) *httptest.ResponseRecorder {
	t.Helper()
	reader, writer := io.Pipe()
	request.Body, request.ContentLength = reader, int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		_ = reader.CloseWithError(io.ErrUnexpectedEOF)
		responses <- response
	}()
	if _, err := writer.Write([]byte(body[:1])); err != nil {
		response := awaitResponse(t, responses)
		t.Fatalf("the server answered %d %s before it read the body (%v)", response.Code, response.Body.String(), err)
	}
	during()
	if _, err := writer.Write([]byte(body[1:])); err != nil {
		t.Fatalf("send the rest of the body: %v", err)
	}
	_ = writer.Close()
	return awaitResponse(t, responses)
}

func TestAHeldApproverRelaysNoApproval(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	broker := newFakeBrokerRig(t)
	broker.bodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","kind":"launcher_credential","state":"pending"}`
	stub := ciphertokentest.NewStubBroker(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		agentSecretsURL: broker.server.URL,
		brokerTokens:    stubBrokerTokens(t, stub),
		standing:        standingAnswers{},
	})
	personal := personalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
	brokerCaller := newBrokerCaller(t)
	const brokerToken, sessionToken = "alices-approve-only-token", "alices-session-token"
	stub.Says(brokerToken, approveOnlyAnswer(brokerCaller.jkt))
	stub.Says(sessionToken, personScopedTokenAnswer(brokerCaller.jkt))
	for _, credential := range []struct {
		name    string
		earlier string
		request func(route decisionRoute) *http.Request
		whoami  func() *http.Request
	}{
		{"alice's personal token", "", func(route decisionRoute) *http.Request {
			request := httptest.NewRequest(route.method, route.path, nil)
			request.Header.Set("Authorization", "Bearer "+personal)
			return request
		}, nil},
		{"alice's broker token", "", func(route decisionRoute) *http.Request {
			return brokerCaller.presenting(t, route.method, route.path, brokerToken, nil)
		}, func() *http.Request {
			return brokerCaller.presenting(t, http.MethodGet, "/api/v1/whoami", sessionToken, nil)
		}},
		{"alice's browser", "g-alices-earlier-account", func(route decisionRoute) *http.Request {
			request := httptest.NewRequest(route.method, route.path, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			return request
		}, nil},
	} {
		for _, route := range decisionRoutes {
			t.Run(credential.name+", "+route.name, func(t *testing.T) {
				priorRelays := broker.relaysSince(0)
				if response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {}); response.Code != http.StatusOK {
					t.Fatalf("the decision while alice is not held = %d %s, want 200", response.Code, response.Body.String())
				}
				if relayed := broker.relaysSince(len(priorRelays)); !slices.ContainsFunc(relayed, func(relay credentialRelay) bool { return relay.route == route.relayed }) {
					t.Fatalf("the decision while alice is not held reached the broker as %v, want %s among them", relayed, route.relayed)
				}
				if credential.whoami != nil {
					if response := httpServe(handler, credential.whoami()); response.Code != http.StatusOK {
						t.Fatalf("GET /api/v1/whoami with %s's session token while she is not held = %d %s, want 200", credential.name, response.Code, response.Body.String())
					}
				}

				before := len(broker.relaysSince(0))
				defer func() {
					releasePerson(t, database, "alice")
					served.Deps.IdentityCache.ForgetLogin("alice")
				}()
				response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {
					holdPerson(t, database, "alice", credential.earlier)
					served.Deps.IdentityCache.ForgetLogin("alice")
				})
				refusal := requireHeldRefusal(t, response, "the decision whose body arrived once alice was held")
				if credential.earlier != "" && !strings.Contains(refusal.Error, "alice") {
					t.Fatalf("the refusal of a decision at the address another account signed in to says %q, want it to name the address alice", refusal.Error)
				}
				for _, relay := range broker.relaysSince(before) {
					if strings.HasPrefix(relay.route, "POST /v1/credential-requests/") {
						t.Fatalf("the decision whose body arrived once alice was held reached the broker as %s, want no decision relayed", relay.route)
					}
				}
				if credential.whoami != nil {
					requireHeldRefusal(t, httpServe(handler, credential.whoami()), "GET /api/v1/whoami with "+credential.name+"'s session token while she is held")
				}
			})
		}
	}
	t.Run("alice's broker token, held by the broker's answer alone", func(t *testing.T) {
		const heldToken, heldSession = "alices-approve-only-token-the-broker-answers-held", "alices-session-token-the-broker-answers-held"
		held, heldSessionAnswer := approveOnlyAnswer(brokerCaller.jkt), personScopedTokenAnswer(brokerCaller.jkt)
		held.Held, heldSessionAnswer.Held = true, true
		stub.Says(heldToken, held)
		stub.Says(heldSession, heldSessionAnswer)
		const words = "Dispatch holds alice's credentials; they work again once Dispatch confirms them"
		if refusal := requireHeldRefusal(t, httpServe(handler, brokerCaller.presenting(t, http.MethodGet, "/api/v1/whoami", heldSession, nil)),
			"GET /api/v1/whoami with a broker token the broker answers held, alice's row recording no hold"); refusal.Error != words {
			t.Fatalf("the refusal of a broker token the broker answers held says %q, want the Envoy listener's words %q", refusal.Error, words)
		}
		before := len(broker.relaysSince(0))
		approve := decisionRoutes[0]
		requireHeldRefusal(t, httpServe(handler, withBody(brokerCaller.presenting(t, approve.method, approve.path, heldToken, nil), approve.body)),
			"the approve sent with a broker token the broker answers held")
		for _, relay := range broker.relaysSince(before) {
			if strings.HasPrefix(relay.route, "POST /v1/credential-requests/") {
				t.Fatalf("the approve sent with a broker token the broker answers held reached the broker as %s, want no decision relayed", relay.route)
			}
		}
	})
}

func httpServe(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func withBody(request *http.Request, body string) *http.Request {
	request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func requireClosedByTheHeartbeatAfter(t *testing.T, fake *clocktest.Fake, client *socketClient, next time.Time, heartbeat time.Duration, what string) {
	t.Helper()
	for _, at := range []time.Time{next, next.Add(heartbeat)} {
		fake.Set(at)
		after := at.Add(heartbeat)
		testwait.Until(t, what+": the socket's end, or its heartbeat armed for "+after.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, !client.open() || slices.ContainsFunc(armed, after.Equal)
		})
		if !client.open() {
			break
		}
	}
	if client.open() {
		t.Fatalf("%s stayed open through its heartbeat at %s, the first after its person was held, want it closed with 1008", what, next.Format(time.RFC3339Nano))
	}
	// A held person signs in again: the socket closes (1008), and is not rotated, as an expired
	// credential is (4001, which the page answers by reopening it at once through her credential).
	switch code, _ := client.closeCode(t); code {
	case gws.ClosePolicyViolation:
	case contracts.LiveSocketMaxAgeClose:
		t.Fatalf("%s was rotated (%d) once its person was held, want it closed with 1008", what, code)
	default:
		t.Fatalf("%s closed with %d once its person was held, want 1008", what, code)
	}
}

func TestALiveSocketOfAHeldPersonCloses(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	t.Run("a personal token's socket", func(t *testing.T) {
		t.Parallel()
		resolutions := clocktest.New(time.Now())
		opened := resolutions.Now()
		rig := newLiveSocketRig(t, testServerOptions{clock: resolutions, liveSocketClock: clocktest.Held(), standing: standingAnswers{}})
		heartbeat := rig.served.Deps.CredentialCheck
		token := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
		client := rig.dial(t, withBearer(token))

		next := driveHeartbeats(t, rig.served, resolutions, opened.Add(heartbeat), 3, heartbeat, 1)
		client.sentNothingUnread(t, "the socket of alice's personal token while she is not held")
		holdPerson(t, rig.database, "alice", "")
		rig.served.Deps.IdentityCache.ForgetLogin("alice")
		requireClosedByTheHeartbeatAfter(t, resolutions, client, next, heartbeat, "the socket of alice's personal token")
	})
	t.Run("a broker token's socket, held through introspection alone", func(t *testing.T) {
		t.Parallel()
		answer := liveNamedTokenAt("", time.Now())
		heartbeat, err := ciphertoken.ValidFor(answer)
		if err != nil {
			t.Fatal(err)
		}
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		broker := ciphertokentest.NewStubBroker(t)
		rig := newLiveSocketRig(t, testServerOptions{
			clock: fake, liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(), credentialCheck: heartbeat,
			brokerTokens: stubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now }),
			standing:     standingAnswers{},
		})
		caller := newBrokerCaller(t)
		const token = "alices-broker-token-holding-the-socket-open"
		broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client := rig.dial(t, presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))

		next := driveHeartbeats(t, rig.served, fake, opened.Add(heartbeat), 3, heartbeat, 1)
		client.sentNothingUnread(t, "the socket of alice's broker token while the broker answers her not held")
		held := liveNamedTokenAt(caller.jkt, opened)
		held.Held = true
		broker.Says(token, held)
		requireClosedByTheHeartbeatAfter(t, fake, client, next, heartbeat, "the socket of alice's broker token")
		var recorded bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = 'alice'`).Scan(&recorded); err != nil || recorded {
			t.Fatalf("alice's row records a hold (%t, %v): the socket was to close on the broker's answer alone", recorded, err)
		}
	})
}

func TestAPersonalTokenSocketClosesWithinNineSecondsOfAHold(t *testing.T) {
	for _, sameProcess := range []bool{true, false} {
		name := "second process reaches the cache deadline"
		if sameProcess {
			name = "writing process drops before the next check"
		}
		t.Run(name, func(t *testing.T) {
			hold := newGoogleHold(t)
			const person = "ada@" + holdDomainOfTheseTests
			hold.signIn(person, "g-ada")
			fake := clocktest.New(time.Now())
			cache := identity.NewCache(fake)
			hold.membership.Cache = cache
			if !sameProcess {
				hold.membership.Cache = identity.NewCache(fake)
			}
			rig := newLiveSocketRig(t, testServerOptions{
				store: hold.database, standing: hold.membership, identityCache: cache, clock: fake,
				liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(),
			})
			check := rig.served.Deps.CredentialCheck
			if budget := identity.IdentityCacheTTL + check + defaultSocketCheckBound; budget > 9*time.Second {
				t.Fatalf("credential cache + next check + check time = %s, want at most 9s", budget)
			}
			token := personalTokenOwnedBy(t, hold.database, person, model.ScopePerson)
			client := rig.dial(t, withBearer(token))
			heldAt := fake.Now()
			first := heldAt.Add(check)
			awaitArmedAt(t, fake, "the first credential check", first)
			hold.google.RefuseRefreshOf(person)
			hold.confirmedAgo(person, 2*identity.MembershipMaxAge)
			if _, err := hold.membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.recordsAHold(person) {
				t.Fatalf("refresh did not commit the hold: %v", err)
			}
			next := first
			if !sameProcess {
				for next.Before(heldAt.Add(identity.IdentityCacheTTL)) {
					next = driveHeartbeats(t, rig.served, fake, next, 1, check, 1)
				}
			}
			fake.Set(next.Add(-time.Nanosecond))
			if !client.open() {
				t.Fatal("the socket closed before the first check that could see the hold")
			}
			awaitArmedAt(t, fake, "the first credential check that can see the hold", next)
			fake.Set(next)
			if _, ended := testwait.Within(client.ended, 9*time.Second-next.Sub(heldAt)); !ended {
				t.Fatal("the socket remained open at the nine-second hold bound")
			}
			if code, _ := client.closeCode(t); code != gws.ClosePolicyViolation {
				t.Fatalf("the first check that could see the hold closed with %d, want 1008", code)
			}
			if elapsed := next.Sub(heldAt) + defaultSocketCheckBound; elapsed > 9*time.Second {
				t.Fatalf("close-check bound after the hold = %s, want at most 9s", elapsed)
			}
		})
	}
}

func TestAMintAtAnAddressAnotherAccountHoldsIsRefused(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	handler, database, _ := newTestServer(t, testServerOptions{standing: standingAnswers{}})
	token := mintAgentToken(t, handler)
	countTokens := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from agent_tokens where owner = 'alice' and scopes = '{person,approve}'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	holdPerson(t, database, "alice", "g-alices-earlier-account")
	before := countTokens()
	for _, write := range []struct {
		name, method, path string
		body               any
	}{
		{"the v1 mint", http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "after another account signed in"}},
		{"the v2 mint", http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "after another account signed in"}},
		{"the v1 scope change", http.MethodPatch, "/api/v1/me/agent-tokens/" + token.ID, map[string]any{"scopes": []string{"person", "approve", "p0"}}},
		{"the v2 scope change", http.MethodPatch, "/api/v2/me/agent-tokens/" + token.ID, map[string]any{"scopes": []string{"person", "approve", "p0"}}},
	} {
		refusal := requireHeldRefusal(t, dispatchRequest(t, handler, write.method, write.path, write.body, "alice"),
			write.name+" by alice's browser while another account's sign-in holds her address")
		if !strings.Contains(refusal.Error, "alice") {
			t.Fatalf("%s's refusal says %q, want it to name the address alice", write.name, refusal.Error)
		}
	}
	if after := countTokens(); after != before {
		t.Fatalf("alice holds %d tokens of person and approve after the refused writes, %d before: a refused mint or scope change wrote", after, before)
	}

	releasePerson(t, database, "alice")
	holdPerson(t, database, "alice", "")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "under a hold Google's refusal records"}, "alice")
	requireHeldRefusal(t, response, "a mint while Google's recorded refusal stands")
	if after := countTokens(); after != before {
		t.Fatalf("a mint under Google's recorded refusal added a token: count=%d, before=%d", after, before)
	}
}
