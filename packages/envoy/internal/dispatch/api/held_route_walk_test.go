package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldWalkCredential is a kind of credential that names a person. The walk presents each kind
// for a held person and for a person whose hold cannot be read.
type heldWalkCredential string

const (
	heldWalkCookie   heldWalkCredential = "cookie session"
	heldWalkPersonal heldWalkCredential = "personal token"
	heldWalkBroker   heldWalkCredential = "broker token"
)

// heldWalkCredentials is the credentials naming a person that a route of the auth cell admits,
// as TestRoutesTableAuthCellsMatchHandlers holds each cell: all three on `any`, a personal token
// and a broker token on `bearer`, and the browser's sign-in alone on `browser` and `sign-in`. A
// public row that names scopes or authorities (gated) admits all three. The deployment's shared
// agent token (Deps.AgentTokens, "agent-token" here) names no person, so no hold of a person can
// apply to it, and the walk does not present it. known is false for an auth cell it does not name.
func heldWalkCredentials(cell routeAuth) (credentials []heldWalkCredential, known bool) {
	switch cell {
	case authAny, authPublic:
		return []heldWalkCredential{heldWalkCookie, heldWalkPersonal, heldWalkBroker}, true
	case authBearer:
		return []heldWalkCredential{heldWalkPersonal, heldWalkBroker}, true
	case authBrowser, authSignIn:
		return []heldWalkCredential{heldWalkCookie}, true
	}
	return nil, false
}

// heldWalkCallers is how many callers the walk presents each credential as: a held person and a
// person whose hold cannot be read.
const heldWalkCallers = 2

// heldWalkPairsOfTheRows counts the (route, caller) pairs the walk must probe from the route rows
// themselves, not from the routes it walks: every row's /api/v2 route that the OpenAPI document
// lists the caller codes on (openAPIOperationCodes: a row the decoder reads, whose auth is not
// public or that names scopes or authorities), times the credentials its auth cell admits, times
// the two callers.
func heldWalkPairsOfTheRows(t *testing.T) (pairs, routes int) {
	t.Helper()
	for _, row := range (&server{}).routeRows() {
		gated := len(row.OAuthScopes) > 0 || len(row.Authorities) > 0
		if row.OfINFRA979 || (row.Auth == authPublic && !gated) {
			continue
		}
		credentials, known := heldWalkCredentials(row.Auth)
		if !known {
			t.Fatalf("the row %s %s is %q, an auth cell the walk names no credential for", row.Method, row.Pattern, row.Auth)
		}
		routes++
		pairs += heldWalkCallers * len(credentials)
	}
	return pairs, routes
}

// heldWalkCaller is one person the walk presents, with each credential of theirs and the
// refusal the OpenAPI document lists for them.
type heldWalkCaller struct {
	state    string
	want     apicode.Code
	cookie   *http.Cookie
	personal string
	broker   string
}

// unreadableHoldRead fails, once armed, every read of its person's people row that carries the
// row's hold (held_since > signed_in_at), as a database that cannot answer fails it: a broker
// token's read of the recorded hold (recordedHold) and the browser sign-in's read of the
// membership (identity.Membership.Confirm), which carries those columns. A personal token's hold
// is read from Standing where the row does not decide it (personHold); the walk makes Standing
// unable to answer for that.
type unreadableHoldRead struct {
	person string
	armed  atomic.Bool
	failed atomic.Int64
}

func (f *unreadableHoldRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || !strings.Contains(data.SQL, "held_since > ") {
		return ctx
	}
	for _, arg := range data.Args {
		if value, ok := arg.(string); ok && value == f.person {
			f.failed.Add(1)
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			return cancelled
		}
	}
	return ctx
}

func (*unreadableHoldRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func heldWalkBody(response *httptest.ResponseRecorder) string {
	body := strings.TrimSpace(response.Body.String())
	if len(body) > 240 {
		return body[:240] + "..."
	}
	return body
}

// heldWalkNewRoutes are the routes main added in #13724, which the walk names in its log.
var heldWalkNewRoutes = []string{
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}",
	"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}",
	"GET /api/v2/issues/{key}/runs/{run}/report",
	"PUT /api/v2/issues/{key}/runs/{run}/report",
	"GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}",
}

// The OpenAPI document lists 401 MEMBERSHIP_HELD and 503 IDENTITY_UNAVAILABLE on every /api/v2
// operation whose route is not public or names scopes or authorities (openAPIOperationCodes,
// callerCodes). The walk takes each route of (&server{}).routes() whose operation lists both, and
// presents every credential naming a person that the route's auth cell admits
// (heldWalkCredentials) twice: for a held person, which must answer 401 MEMBERSHIP_HELD, and for a
// person whose hold cannot be read, which must answer 503 IDENTITY_UNAVAILABLE.
//
// The server is a Google deployment's: the browser's sign-in is the signed session cookie
// (identity.CookieIdentity with its Membership), and Standing holds people. The held person signed
// in, and their row then recorded the hold another Google account's sign-in records
// (held_earlier_sub), so their session is live while they are held. The other person's
// confirmation is two hours old, Standing cannot answer for them, and every read of their row
// that carries the hold fails (unreadableHoldRead).
//
// The walk counts the pairs it probed and holds the count to the one the route rows give
// (heldWalkPairsOfTheRows), so a walk that reaches fewer routes, or none, fails.
func TestEveryRouteRefusesAHeldCallerAndOneWhoseHoldCannotBeRead(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	const held, unreadable = "held@example.com", "unreadable@example.com"
	ctx := t.Context()
	unread := &unreadableHoldRead{person: unreadable}
	database := storetest.TracedStore(t, storetest.Open(t), unread)
	cache := identity.NewCache(clocktest.New(time.Now()))
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	membership := &identity.Membership{People: people, Sessions: sessions, Rule: identity.DomainRule{Domain: "example.com"}, Cache: cache}
	broker := ciphertokentest.NewStubBroker(t)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store:         database,
		standing:      standingAnswers{},
		identity:      identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership, Cache: cache},
		identityCache: cache,
		brokerTokens:  stubBrokerTokens(t, broker),
	})
	presenter := newBrokerCaller(t)
	callerOf := func(person, state string, want apicode.Code) heldWalkCaller {
		t.Helper()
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
		token := "a-broker-token-of-" + person
		answer := liveNamedToken(presenter.jkt)
		answer.Person = person
		broker.Says(token, answer)
		return heldWalkCaller{
			state: state, want: want, cookie: cookie, broker: token,
			personal: personalTokenOwnedBy(t, database, person, model.ScopePerson, model.ScopeApprove),
		}
	}
	callers := []heldWalkCaller{
		callerOf(held, "who is held", apicode.MembershipHeld),
		callerOf(unreadable, "whose hold cannot be read", apicode.IdentityUnavailable),
	}
	holdPerson(t, database, held, "g-earlier-account")
	if _, err := database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, unreadable); err != nil {
		t.Fatalf("date the confirmation of %s two hours back: %v", unreadable, err)
	}
	unread.armed.Store(true)

	var keys atomic.Int64
	probe := func(t *testing.T, route apiRoute, credential heldWalkCredential, caller heldWalkCaller) *httptest.ResponseRecorder {
		t.Helper()
		path := readOnlyProbePath(route.Pattern)
		var body any
		if route.Method != http.MethodGet && route.Body.Kind != bodyNone {
			body = routeProbePayload(route)
		}
		var request *http.Request
		switch credential {
		case heldWalkCookie:
			request = brokerRequest(t, route.Method, path, body, "", "")
			request.AddCookie(caller.cookie)
		case heldWalkPersonal:
			request = brokerRequest(t, route.Method, path, body, "Bearer "+caller.personal, "")
		case heldWalkBroker:
			request = presenter.presenting(t, route.Method, path, caller.broker, body)
		default:
			t.Fatalf("the walk presents no credential %q", credential)
		}
		if route.Method != http.MethodGet {
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("held-walk-%d", keys.Add(1)))
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return testwait.Receive(t, fmt.Sprintf("the %s of the person %s on %s %s to answer", credential, caller.state, route.Method, route.Pattern), answered)
	}

	// CONTROL ONLY, never merged: the walk's route list is empty, so the count guard must fail.
	routes := (&server{}).routes()[:0]
	var probed atomic.Int64
	var mu sync.Mutex
	answers := map[string][]string{}
	walkedRoutes := 0
	cells := map[string]int{}
	t.Run("walk", func(t *testing.T) {
		for _, route := range routes {
			if !route.v2Bound() {
				continue
			}
			name := route.Method + " " + route.Pattern
			listed := openAPIOperationCodes(route)
			_, listsHeld := listed[apicode.MembershipHeld.Name()]
			_, listsUnreadable := listed[apicode.IdentityUnavailable.Name()]
			if listsHeld != listsUnreadable {
				t.Errorf("%s lists %s: %t and %s: %t, want both or neither", name, apicode.MembershipHeld.Name(), listsHeld, apicode.IdentityUnavailable.Name(), listsUnreadable)
			}
			if !listsHeld || !listsUnreadable {
				continue
			}
			credentials, known := heldWalkCredentials(route.Auth)
			if !known {
				t.Errorf("%s is %q, an auth cell the walk names no credential for", name, route.Auth)
				continue
			}
			walkedRoutes++
			cell := string(route.Auth)
			if len(route.OAuthScopes) > 0 || len(route.Authorities) > 0 {
				cell += " (gated)"
			}
			cells[cell]++
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				for _, credential := range credentials {
					for _, caller := range callers {
						response := probe(t, route, credential, caller)
						probed.Add(1)
						code := refusalCode(response.Body.Bytes())
						mu.Lock()
						answers[name] = append(answers[name], fmt.Sprintf("%s %s: %d %s", credential, caller.state, response.Code, code))
						mu.Unlock()
						if response.Code != caller.want.Status() || code != caller.want.Name() {
							t.Errorf("%s with the %s of the person %s answered %d %s, want %d %s",
								name, credential, caller.state, response.Code, heldWalkBody(response), caller.want.Status(), caller.want.Name())
						}
					}
				}
			})
		}
	})

	wantPairs, wantRoutes := heldWalkPairsOfTheRows(t)
	byCell := make([]string, 0, len(cells))
	for cell, count := range cells {
		byCell = append(byCell, fmt.Sprintf("%s: %d", cell, count))
	}
	sort.Strings(byCell)
	t.Logf("the walk probed %d (route, caller) pairs over %d routes (%s); the route rows give %d pairs over %d routes",
		probed.Load(), walkedRoutes, strings.Join(byCell, ", "), wantPairs, wantRoutes)
	if probed.Load() == 0 {
		t.Fatalf("count guard: the walk probed no (route, caller) pair, and the route rows give %d pairs over %d routes", wantPairs, wantRoutes)
	}
	if got := probed.Load(); got != int64(wantPairs) || walkedRoutes != wantRoutes {
		t.Fatalf("count guard: the walk probed %d (route, caller) pairs over %d routes, and the route rows give %d pairs over %d routes",
			got, walkedRoutes, wantPairs, wantRoutes)
	}
	if unread.failed.Load() == 0 {
		t.Errorf("no read of %s's hold failed: the walk never made a hold read fail", unreadable)
	}
	for _, name := range heldWalkNewRoutes {
		got := answers[name]
		if len(got) == 0 {
			t.Errorf("the walk did not walk %s, which #13724 added", name)
			continue
		}
		t.Logf("walked %s (added in #13724): %s", name, strings.Join(got, "; "))
	}
}
