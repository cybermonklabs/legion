// held_person_test.go holds a person's credentials at Dispatch: a personal token and a broker
// token of a person Dispatch holds are refused 401 MEMBERSHIP_HELD at each request and at each
// heartbeat of a socket they opened, a held person decides no machine login, and a sign-in that
// holds the address another Google account had makes no personal token. Each test fails, never
// skips, when DISPATCH_TEST_DATABASE_URL is unset.
package api

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireHoldDatabase fails t when DISPATCH_TEST_DATABASE_URL names no server, where storetest.Open
// skips: a check that names these tests passes only on a run that reached Postgres.
func requireHoldDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the tests of a held person's credentials need a disposable test database server")
	}
}

// holdPerson records a hold of email's people row as Google's refusal records one: held_since
// later than signed_in_at. With earlier, it is the hold another Google account's sign-in records
// while the address's earlier access lasts, naming that earlier account's subject.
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

// releasePerson ends the hold holdPerson recorded, as the person's next sign-in does.
func releasePerson(t *testing.T, database *store.Store, email string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update people set held_since = null, held_earlier_sub = null where email = $1`, email); err != nil {
		t.Fatalf("release %s: %v", email, err)
	}
}

// heldRefusal reads response as a refusal and fails t unless it is 401 MEMBERSHIP_HELD, naming
// what of whom was answered.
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

// holdDomainOfTheseTests is the Workspace domain the fake Google's people are members of.
const holdDomainOfTheseTests = "other.example"

// googleHold is the hold as one Dispatch process under the Google sign-in rule keeps it: the real
// people store on a database of its own, the fake Google of oidctest, whose code flow signs people
// in and refreshes them, and the Membership that answers whether a person is held over both.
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

// googleHoldRedirect is the sign-in callback the fake Google sends each code to.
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
	hold.membership = &identity.Membership{People: hold.people, Sessions: hold.sessions, SignIn: flow, Rule: hold.rule}
	return hold
}

// signIn signs email's Google account subject in through the fake Google, as the sign-in callback
// does: the rule names the person, and WriteSignIn records them with their account and refresh
// token.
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

// confirmedAgo dates email's last confirmation age back, on the database's clock.
func (h *googleHold) confirmedAgo(email string, age time.Duration) {
	h.t.Helper()
	if _, err := h.database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - make_interval(secs => $2) where email = $1`, email, age.Seconds()); err != nil {
		h.t.Fatalf("date the confirmation of %s %s back: %v", email, age, err)
	}
}

// recordsAHold reads whether email's row records a hold: held_since later than signed_in_at.
func (h *googleHold) recordsAHold(email string) bool {
	h.t.Helper()
	var held bool
	if err := h.database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = $1`, email).Scan(&held); err != nil {
		h.t.Fatalf("read the hold of %s: %v", email, err)
	}
	return held
}

// TestAPersonalTokenOfASpelledOwnerIsHeld: a personal token whose owner is stored in another
// spelling than people.email's, upper case or with white space around it, is held when that person
// is. erin's confirmation is two hours old and the fake Google refuses her refresh, so only the
// refresh her token's own request makes (Standing, through the token check's join of her people
// row) can hold her: her token's first request is refused 401 MEMBERSHIP_HELD, and her row then
// records the hold. bob, whose token's owner is spelled in capitals too and whom Google confirms, is
// served, so the check answers each person by their own row.
//
// Control: remove both canonicalisations in Go, the token check's and Standing's own. The join
// finds no row for erin's spelled owner, her first request is served, and the test fails naming
// the owner.
func TestAPersonalTokenOfASpelledOwnerIsHeld(t *testing.T) {
	// Not parallel: erin's first request is refused only once Standing's refresh has finished
	// inside its 2-second wait (identity's standingWait), a bound on the wall clock that the
	// package's parallel load can pass.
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

// TestARuleThatHoldsNobodyLeavesARecordedHoldUnread: only the Google sign-in rule holds anyone
// (identity.SignInRule.Holds). Under the sign-in pool's rule a people row that still records a
// hold, from a deployment that ran the Google rule before, holds nobody: alice's personal token is
// served. The same row under the Google rule refuses it 401 MEMBERSHIP_HELD.
//
// Control: decide a token's row as though every reader's rule held people. The pool's row refuses
// alice's token, and the test fails naming it.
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
			membership := &identity.Membership{People: people, Sessions: peoplestore.NewPgSessionStore(database.Pool), Rule: rule.rule}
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

// TestATokenWhoseHoldCannotBeReadIsRefusedUnavailable: a personal token whose owner's row cannot
// decide the hold, a refresh token stored and the last confirmation two hours old, asks Standing,
// and a Standing that cannot answer is no answer: the token is refused 503 IDENTITY_UNAVAILABLE,
// never served as not held. The same row confirmed now decides from the row alone, Standing is
// not asked, and the token is served.
//
// Control: read a Standing failure as not held. The two-hour row is served 200, and the test fails
// naming it.
func TestATokenWhoseHoldCannotBeReadIsRefusedUnavailable(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	handler, database, _ := newTestServer(t, testServerOptions{standing: standingAnswers{}})
	token := personalTokenOwnedBy(t, database, "alice", model.ScopePerson)
	confirm := func(age string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update people set refresh_token = 'sealed', confirmed_at = now() - $2::interval where email = $1
		`, "alice", age); err != nil {
			t.Fatalf("date alice's confirmation %s back: %v", age, err)
		}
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

// decisionRoute is one of the routes that relay a machine login's decision to the broker, the
// body it is sent, and the broker route the decision reaches.
type decisionRoute struct {
	name, method, path, body, relayed string
}

var decisionRoutes = []decisionRoute{
	{"the v1 approve", http.MethodPost, "/api/v1/credential-requests/rec1/approve", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v1 deny", http.MethodPost, "/api/v1/credential-requests/rec1/deny", `{"code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
	{"the v2 state approved", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"approved","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/approve"},
	{"the v2 state denied", http.MethodPut, "/api/v2/credential-requests/rec1/state", `{"state":"denied","code":"ABCD-1234"}`, "POST /v1/credential-requests/rec1/deny"},
}

// decideWhileTheBodyArrives serves request through handler on a goroutine of its own, its body sent
// through a pipe: once the server has read the body's first byte, which every layer reads only
// after it has resolved the caller, during runs, and then the rest of the body is sent. It answers
// the response. A server that answers before it reads the body fails t, naming that answer.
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

// TestAHeldApproverRelaysNoApproval: a machine login's approve or deny reads its caller's hold
// again once the body has arrived, right before Dispatch relays the decision to the broker, on the
// v1 routes and on PUT /api/v2/credential-requests/{id}/state alike. For each credential a person
// decides with, alice's own: her personal token and her broker token, held by the hold Google's
// refusal records, and her browser, held by the hold another Google account's sign-in to her
// address records, which leaves her a browser session. Each decision is resolved while alice is not
// held, the hold is recorded while its body is still arriving, and the decision is then refused
// 401 MEMBERSHIP_HELD with no decision reaching the broker; the browser's refusal names her
// address as the one another account signed in to. Each is first sent while she is not held, and
// reaches the broker. While she is held her broker token is refused at its own resolution too, on
// GET /api/v1/whoami; and a broker token the broker answers held, her row recording no hold, is
// refused with the Envoy listener's words, on whoami and on an approve, which reaches no broker.
//
// Controls: leave putCredentialRequestStateV2 relaying with no read of the hold, as on main, and
// its rows fail, the broker recording an approve and a deny; make brokerTokenActor skip the hold,
// and the broker-token rows' whoami and the broker-held row fail.
func TestAHeldApproverRelaysNoApproval(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	broker := newFakeBrokerRig(t)
	broker.bodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","kind":"launcher_credential","state":"pending"}`
	stub := ciphertokentest.NewStubBroker(t)
	handler, database, _ := newTestServer(t, testServerOptions{
		agentSecretsURL: broker.server.URL,
		brokerTokens:    stubBrokerTokens(t, stub),
		standing:        standingAnswers{},
	})
	personal := personalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
	brokerCaller := newBrokerCaller(t)
	// brokerToken decides, as an approve-only token does; sessionToken is the same person's
	// session token, which reads GET /api/v1/whoami.
	const brokerToken, sessionToken = "alices-approve-only-token", "alices-session-token"
	stub.Says(brokerToken, approveOnlyAnswer(brokerCaller.jkt))
	stub.Says(sessionToken, personScopedTokenAnswer(brokerCaller.jkt))
	for _, credential := range []struct {
		name string
		// earlier is the subject of the account whose access another account's sign-in holds
		// alice's address for, and "" for the hold Google's refusal records.
		earlier string
		request func(route decisionRoute) *http.Request
		// whoami, where it is set, is a GET /api/v1/whoami with a broker token of the same person
		// that may read it, which is refused while alice is held, at its own resolution of the caller.
		whoami func() *http.Request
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
				served := broker.relaysSince(0)
				if response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {}); response.Code != http.StatusOK {
					t.Fatalf("the decision while alice is not held = %d %s, want 200", response.Code, response.Body.String())
				}
				if relayed := broker.relaysSince(len(served)); !slices.ContainsFunc(relayed, func(relay credentialRelay) bool { return relay.route == route.relayed }) {
					t.Fatalf("the decision while alice is not held reached the broker as %v, want %s among them", relayed, route.relayed)
				}
				if credential.whoami != nil {
					if response := httpServe(handler, credential.whoami()); response.Code != http.StatusOK {
						t.Fatalf("GET /api/v1/whoami with %s's session token while she is not held = %d %s, want 200", credential.name, response.Code, response.Body.String())
					}
				}

				before := len(broker.relaysSince(0))
				defer releasePerson(t, database, "alice")
				response := decideWhileTheBodyArrives(t, handler, credential.request(route), route.body, func() {
					holdPerson(t, database, "alice", credential.earlier)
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

// httpServe serves request through handler and answers the response.
func httpServe(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// withBody gives request body as its JSON body.
func withBody(request *http.Request, body string) *http.Request {
	request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

// requireClosedByTheHeartbeatAfter moves fake through next, the first heartbeat after the test held
// the socket's person, and the one after it, and fails t unless the socket closes with 1008 by
// then. The server arms each heartbeat as it takes the one before, and then resolves its caller: a
// check of the heartbeat before next can still be running when the test holds the person, and a
// socket that check refuses closes sooner. A refused check arms no heartbeat after its own, so the
// heartbeat two after next, armed while the socket is open, shows that next's check found the
// caller still resolving.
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
	if code, _ := client.closeCode(t); code != gws.ClosePolicyViolation {
		t.Fatalf("%s closed with %d once its person was held, want 1008", what, code)
	}
}

// TestALiveSocketOfAHeldPersonCloses: a live socket resolves its caller again at every heartbeat
// (whileCallerResolves), and a credential of a held person no longer resolves. A socket opened with
// alice's personal token outlives three heartbeats, and closes with 1008 at the next heartbeat once
// her row records a hold. A socket opened with her broker token is held through the broker's
// introspection alone, her row recording no hold: its heartbeat comes as often as the verifier
// keeps an answer (AffirmativeCacheTTL), so each heartbeat asks the broker; it outlives three while
// the broker answers her not held, and closes with 1008 at the next once the broker answers held.
//
// Control: leave callerStillResolves asking only whether a broker token is live, as on main. The
// broker token's socket stays open, and the test fails naming it.
func TestALiveSocketOfAHeldPersonCloses(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	t.Run("a personal token's socket", func(t *testing.T) {
		t.Parallel()
		resolutions := clocktest.New(time.Now())
		opened := resolutions.Now()
		rig := newLiveSocketRig(t, testServerOptions{clock: resolutions, liveSocketClock: clocktest.Held(), standing: standingAnswers{}}, nil)
		heartbeat := rig.served.deps.StreamHeartbeat
		token := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
		client := rig.dial(t, withBearer(token))

		next := driveHeartbeats(t, resolutions, opened.Add(heartbeat), 3, heartbeat, 1)
		client.sentNothingUnread(t, "the socket of alice's personal token while she is not held")
		holdPerson(t, rig.database, "alice", "")
		requireClosedByTheHeartbeatAfter(t, resolutions, client, next, heartbeat, "the socket of alice's personal token")
	})
	t.Run("a broker token's socket, held through introspection alone", func(t *testing.T) {
		t.Parallel()
		heartbeat := ciphertoken.AffirmativeCacheTTL
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		broker := ciphertokentest.NewStubBroker(t)
		rig := newLiveSocketRig(t, testServerOptions{
			clock: fake, liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(), streamHeartbeat: heartbeat,
			brokerTokens: stubBrokerTokens(t, broker, func(options *ciphertoken.Options) { options.Now = fake.Now }),
			standing:     standingAnswers{},
		}, nil)
		caller := newBrokerCaller(t)
		const token = "alices-broker-token-holding-the-socket-open"
		broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client := rig.dial(t, presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))

		next := driveHeartbeats(t, fake, opened.Add(heartbeat), 3, heartbeat, 1)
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

// TestAMintAtAnAddressAnotherAccountHoldsIsRefused: while another Google account's sign-in holds
// alice's address, the browser that sign-in gave mints no personal token and widens none, on
// /api/v1 and /api/v2 alike: each is refused 401 MEMBERSHIP_HELD naming the address, and no token
// is made or changed. The mint and the scope change read that hold under their own lock of her
// people row (Deps.People). A hold Google's refusal records is not this one, and leaves her
// browser's mint as it was: that hold ends the browser's session, which is what refuses it.
//
// Control: make the mint skip its read of the hold. Its rows answer 201, and the test fails naming
// them.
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
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "under a hold Google's refusal records"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("the mint while the hold Google's refusal records stands, which no browser session survives = %d %s, want 201: only another account's sign-in holds the browser's mint", response.Code, response.Body.String())
	}
}
