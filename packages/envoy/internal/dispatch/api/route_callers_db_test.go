package api

// route_callers_db_test.go holds the router to the answer the base gives each kind of caller:
// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit sends every mount's valid request
// (sweepRequests) as each kind of caller, on the sweep's world (route_sweep_world_test.go), and
// holds each answer to its row of testdata/caller_answers_base.json, the table captured from the
// base's own code. It sends each request through the mount's chain with its handler replaced too,
// and reads which layers it passed (callerProbe), and it sends each refused caller's request made
// malformed. Run with -capture-caller-answers, it writes that table in place of reading it.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// captureCallerAnswers makes TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit write the table
// of this tree's answers, and the four route indexes beside it, in place of holding the tree to
// the table. The table is the base's only when the tree's product code is the base's: capture it
// at a commit whose product files equal callerAnswersBaseCommit's, and never at a later one.
var captureCallerAnswers = flag.Bool("capture-caller-answers", false,
	"write testdata/caller_answers_base.json and testdata/route_index_base_*.json from this tree's answers, in place of holding the tree to them")

const (
	// callerAnswersBaseCommit is the commit whose product code the table was captured from, which
	// the table names. Whoever captures it again at another base writes that base here first.
	callerAnswersBaseCommit = "4c0b976615f4f347a4ac581d7e66be2b1f249dbf"
	// callerAnswersCommand is the command that captures the table, from packages/envoy.
	callerAnswersCommand = "DISPATCH_TEST_DATABASE_URL=<a database of your own> go test -count=1 -json " +
		"-run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' ./internal/dispatch/api/ -args -capture-caller-answers"
	// callerAnswersPath is the table, and callerRouteIndexPath the body GET /api/v1 or GET /api/v2
	// answers on a mounted server, by the version and whether the server mounts the test hooks.
	callerAnswersPath    = "testdata/caller_answers_base.json"
	callerRouteIndexPath = "testdata/route_index_base_v%d%s.json"
)

// The sessions and the tokens of the callers the sweep's world does not hold already. Each broker
// token is of a session of its own, so no token's project list stands in for another's
// (recordSessionToken keeps one list for a session).
const (
	callerOtherSession    = "ses_numbat0001"
	callerReaderSession   = "ses_numbat0002"
	callerCutSession      = "ses_numbat0003"
	callerApproverSession = "ses_numbat0004"
	callerOtherDaemon     = legionDaemonSessionPrefix + sweepListed

	callerOwnSessionToken   = "the-callers-own-session-token-of-"
	callerOtherSessionToken = "the-callers-other-session-token"
	callerNoSessionToken    = "the-callers-no-session-token"
	callerReadOnlyToken     = "the-callers-read-only-token"
	callerCutToken          = "the-callers-cut-token"
	callerApproveOnlyToken  = "the-callers-approve-only-token"
	callerOtherDaemonToken  = "the-callers-other-daemon-token"

	// callerIAPDomain is the Workspace domain the Identity-Aware Proxy assertion's account is of.
	callerIAPDomain = "example.com"
)

// capturedCaller is one kind of caller every mount's valid request is sent as. Each kind that can
// act for a person acts for rlsOwner, who owns the sweep's private project, and each that can list
// a project lists it, so a caller the route admits reaches the handler with sight of the request's
// target. Four kinds cannot, and an admitted call of theirs is answered as for a target that is
// not there: the shared token and a service-account token, which list nothing, an approve-only
// token, whose shape lists nothing, and the other project's daemon, whose token names its own
// project.
type capturedCaller struct {
	// id names the kind in a row of the table, and what says what its credential is.
	id, what string
	// bearer is a caller that presents an Authorization header, and person a credential that
	// holds the person scope, as a person at a browser does: the kind of a refusal is decided by
	// them (callerMount.refusal).
	bearer, person bool
	// daemon is a Legion daemon's own broker token, which is sent to a server with
	// Deps.LegionStatusScope on too.
	daemon bool
	// present is send, a request of mount, as the kind presents it on w.
	present func(t *testing.T, w *callerRigWorld, mount callerMount, send sweepSend) *http.Request
}

// capturedCallers is every kind of caller, in the order each mount is sent them. The project's own
// daemon is last, after the other project's: a write's last caller needs no target made after
// it, and on a server with Deps.LegionStatusScope on, where the two daemons are the only callers,
// the other project's is refused most writes and leaves the target to the project's own.
var capturedCallers = []capturedCaller{
	{id: "none", what: "no credential",
		present: func(t *testing.T, _ *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
			return send.request(t, "", "")
		}},
	{id: "cookie", what: rlsOwner + "'s sign-in cookie", person: true,
		present: func(t *testing.T, w *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
			request := send.request(t, "", "")
			request.AddCookie(w.cookie)
			return request
		}},
	{id: "iap", what: "an Identity-Aware Proxy assertion that names " + rlsOwner, person: true,
		present: func(t *testing.T, w *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
			request := send.request(t, "", "")
			request.Header.Set(identity.IAPAssertionHeader, w.rig.assertion)
			return request
		}},
	{id: "shared", what: "the deployment's shared token", bearer: true,
		present: capturedBearer(func(*callerRigWorld) string { return "agent-token" })},
	{id: "personal-person", what: rlsOwner + "'s personal token that holds person and lists " + sweepTarget, bearer: true, person: true,
		present: capturedBearer(func(w *callerRigWorld) string { return w.hidden.aliceToken })},
	{id: "personal-noscope", what: rlsOwner + "'s personal token that holds no scope and lists " + sweepTarget, bearer: true,
		present: capturedBearer(func(w *callerRigWorld) string { return w.scopeless })},
	{id: "personal-person-approve", what: rlsOwner + "'s personal token that holds person and approve and lists " + sweepTarget, bearer: true, person: true,
		present: capturedBearer(func(w *callerRigWorld) string { return w.approving })},
	{id: "session-own", bearer: true,
		what: "the broker token of the session the request names: the {session_id} of its path, or, where its path names none, " +
			sweepTargetSession + ", the session every request of the sweep is made for; acting for " + rlsOwner + ", named scope [" + sweepTarget + "]",
		present: capturedBrokered(func(w *callerRigWorld, mount callerMount, send sweepSend) string {
			session := cmp.Or(mount.sessionOf(send), sweepTargetSession)
			return w.sessionToken(callerOwnSessionToken+session, session, rlsOwner, "dispatch.write", sweepTarget)
		})},
	{id: "session-other", bearer: true,
		what:    "the broker token of " + callerOtherSession + ", a session no request names; acting for " + rlsOwner + ", named scope [" + sweepTarget + "]",
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerOtherSessionToken })},
	{id: "session-none", what: "a live broker token that names no session: a machine login's own access token", bearer: true,
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerNoSessionToken })},
	{id: "read-only", bearer: true, person: true,
		what: "a read-only broker token with no cut: a machine login's token narrowed to reading (read-person), acting for " + rlsOwner +
			" and listing " + sweepTarget,
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerReadOnlyToken })},
	{id: "read-only-cut", bearer: true, person: true,
		what:    "the same read-only broker token with a cut: the database's clock when the token's world was made, after every seeded row",
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerCutToken })},
	{id: "results", what: "a CI job's results token for " + sweepTarget + " on " + sweepTargetRepo, bearer: true,
		present: func(t *testing.T, w *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
			return w.targetResults.present(t, send)
		}},
	{id: "approve-only", what: rlsOwner + "'s approve-only broker token", bearer: true, person: true,
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerApproveOnlyToken })},
	{id: "daemon-other", bearer: true, daemon: true,
		what:    "the broker token of another project's Legion daemon: session " + callerOtherDaemon + ", legion-status, named scope [" + sweepListed + "]",
		present: capturedBrokered(func(*callerRigWorld, callerMount, sweepSend) string { return callerOtherDaemonToken })},
	{id: "service-account", what: "a workload's service-account token, which names a service and no person", bearer: true,
		present: capturedBearer(func(w *callerRigWorld) string { return w.rig.serviceToken })},
	{id: "daemon", bearer: true, daemon: true,
		what: "the broker token of " + sweepTarget + "'s own Legion daemon: session " + sweepTargetDaemon + ", legion-status, named scope [" + sweepTarget + "]",
		present: func(t *testing.T, w *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
			return w.targetDaemon.present(t, send)
		}},
}

// capturedBearer presents the token as a bearer: a personal token, the shared token or a
// service-account token.
func capturedBearer(token func(w *callerRigWorld) string) func(*testing.T, *callerRigWorld, callerMount, sweepSend) *http.Request {
	return func(t *testing.T, w *callerRigWorld, _ callerMount, send sweepSend) *http.Request {
		return send.request(t, "Bearer "+token(w), "")
	}
}

// capturedBrokered presents the broker token under DPoP, with a fresh proof of the world's caller
// key.
func capturedBrokered(token func(w *callerRigWorld, mount callerMount, send sweepSend) string) func(*testing.T, *callerRigWorld, callerMount, sweepSend) *http.Request {
	return func(t *testing.T, w *callerRigWorld, mount callerMount, send sweepSend) *http.Request {
		return w.brokered("", token(w, mount, send)).present(t, send)
	}
}

// callerIdentity is the sign-in of a server the callers are sent to: a browser's session cookie
// (identity.CookieIdentity), else an Identity-Aware Proxy assertion (identity.IAPIdentity), else
// the test header the sweep's own setups sign in with (identity.HeaderIdentity). A deployment runs
// one of the three, and each is the deployment's own; this server takes each, so one world
// answers a cookie, an assertion and the setups.
type callerIdentity struct {
	cookie identity.CookieIdentity
	iap    identity.IAPIdentity
	header identity.HeaderIdentity
}

func (i callerIdentity) Login(r *http.Request) (string, error) {
	switch {
	case auth.HasSessionCookie(r):
		return i.cookie.Login(r)
	case identity.HasIAPAssertion(r):
		return i.iap.Login(r)
	}
	return i.header.Login(r)
}

// callerIAPRule admits the accounts of its Workspace domain as identity.DomainRule does, and
// names each by the part of its address before the @: the login the world's people hold
// (seedRLSPeople), where the domain rule names a person by the whole address.
type callerIAPRule struct{ identity.DomainRule }

func (r callerIAPRule) Person(claims oidc.Claims) (string, error) {
	email, err := r.DomainRule.Person(claims)
	if err != nil {
		return email, err
	}
	login, _, _ := strings.Cut(email, "@")
	return login, nil
}

// callerRig is what every world of one run shares: the keys an Identity-Aware Proxy assertion and
// a service-account token are verified with, and one of each, and the probes every world's server
// tells (callerProbe).
type callerRig struct {
	// iap verifies assertion, which names rlsOwner, on a clock that stands still, so the
	// assertion is live however long the run takes.
	iap       *oidc.IAPVerifier
	assertion string
	// service verifies serviceToken, a workload's projected service-account token.
	service      ServiceTokenVerifier
	serviceToken string
	// probe is told what each request sent through a probe chain passed.
	probe *callerProbe
	// worlds is how many worlds the run made, and making the nanoseconds their making took, summed
	// over the lanes, which the run's tally says.
	worlds, making atomic.Int64
}

func newCallerRig(t *testing.T) *callerRig {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "iap-key")
	keys.Publish(signing)
	judged := clocktest.New(time.Now())
	issuer := newServiceTokenIssuer(t)
	return &callerRig{
		iap: oidc.NewIAPVerifierOn(iapSocketAudience, oidc.NewKeysAt(keys.URL()+"/keys"), judged),
		assertion: keys.Mint(t, signing, map[string]any{
			"iss": oidc.IAPIssuer, "aud": iapSocketAudience, "sub": "accounts.google.com:118000000000000000002",
			"email": rlsOwner + "@" + callerIAPDomain, "hd": callerIAPDomain,
			"iat": judged.Now().Add(-time.Minute).Unix(), "exp": judged.Now().Add(9 * time.Minute).Unix(),
		}),
		service:      issuer.verifier(t),
		serviceToken: issuer.mint(t, serviceTokenAudience),
		probe:        &callerProbe{seen: map[string]callerSeen{}},
	}
}

// callerServer is the two settings of a server the table has a row for: whether it mounts the
// test hooks (Deps.TestHooksEnabled) and whether it holds a Legion issue's writes to the
// legion-status scope (Deps.LegionStatusScope). A deployment's mounts and the two sockets are
// sent to the servers with the test hooks off, and the test hooks to the servers with them on: a
// capture of every mount under both showed no deployment's mount to answer otherwise with the
// hooks on, so each mount is sent under one. Every kind of caller is sent to the server with the
// scope setting off, and the Legion daemons, the callers the setting can answer otherwise, to
// the one with it on too.
type callerServer struct{ hooks, legionStatusScope bool }

var callerServers = []callerServer{{false, false}, {true, false}, {false, true}, {true, true}}

func callerSetting(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (s callerServer) String() string {
	return "test hooks " + callerSetting(s.hooks) + ", LegionStatusScope " + callerSetting(s.legionStatusScope)
}

// callerRigWorld is a world of the sweep whose server takes every kind of caller, with the
// credentials of the kinds the sweep's own world does not hold.
type callerRigWorld struct {
	*sweepWorld
	rig *callerRig
	// cookie is rlsOwner's session cookie, and scopeless and approving her personal tokens that
	// hold no scope and that hold person and approve.
	cookie               *http.Cookie
	scopeless, approving string
}

// world is a world of its own on a clone of sweep-full, served as server names, holding every
// kind's credential, its server telling the rig's probe each layer a request passes (chainProbe).
func (rig *callerRig) world(t *testing.T, server callerServer) *callerRigWorld {
	t.Helper()
	began := time.Now()
	world := &callerRigWorld{rig: rig}
	var sessions *store.PgSessionStore
	world.sweepWorld = newSweepWorldOn(t, sweepWorldOptions{
		full: true, testHooks: server.hooks, legionStatusScope: server.legionStatusScope, oidc: rig.service,
		identity: func(database *store.Store) identity.Identity {
			sessions = store.NewPgSessionStore(database.Pool)
			header := headerIdentity(database)
			return callerIdentity{
				cookie: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
				iap:    identity.IAPIdentity{Verifier: rig.iap, Rule: callerIAPRule{identity.DomainRule{Domain: callerIAPDomain}}, People: header.People},
				header: header,
			}
		},
	})
	world.served.chainProbe = rig.probe.layer
	generation, err := sessions.EnsureSession(t.Context(), rlsOwner)
	if err != nil {
		t.Fatalf("start %s's browser session: %v", rlsOwner, err)
	}
	if world.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(rlsOwner, generation, testSigningKey, false)); err != nil {
		t.Fatalf("parse %s's session cookie: %v", rlsOwner, err)
	}
	world.scopeless = sweepPersonalToken(t, world.database, rlsOwner, sweepTarget)
	world.approving = sweepPersonalToken(t, world.database, rlsOwner, sweepTarget, model.ScopePerson, model.ScopeApprove)

	jkt := world.caller.jkt
	world.sessionToken(callerOtherSessionToken, callerOtherSession, rlsOwner, "dispatch.write", sweepTarget)
	world.sessionToken(callerOtherDaemonToken, callerOtherDaemon, rlsOwner, ciphertoken.ScopeLegionStatus, sweepListed)
	world.broker.Says(callerNoSessionToken, machineLoginToken(jkt))
	// The two read-only tokens list the private project, as every credential that is no browser
	// must to read it (access.CredentialCovers). An approve-only token lists nothing, by its
	// shape, and reads no private project.
	narrowed := ciphertokentest.NarrowedAnswers(t, jkt, callerReaderSession, time.Now().Add(time.Hour).Unix())
	reader := narrowed["machine-login"]
	reader.Person, reader.Projects = rlsOwner, []string{sweepTarget}
	world.broker.Says(callerReadOnlyToken, reader)
	cut := narrowed["machine-login-with-a-cut"]
	if cut.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cut.Session, cut.Person, cut.Projects = callerCutSession, rlsOwner, []string{sweepTarget}
	cut.AsOf = databaseCut(t, world.database).String()
	world.broker.Says(callerCutToken, cut)
	approver := approveOnlyAnswer(jkt)
	approver.Session, approver.Person = callerApproverSession, rlsOwner
	world.broker.Says(callerApproveOnlyToken, approver)
	rig.worlds.Add(1)
	rig.making.Add(int64(time.Since(began)))
	return world
}

// callerMount is one mount the table has rows for: a row of the route table, or one of the two
// sockets register mounts beside it.
type callerMount struct {
	method, pattern string
	// route is the mount's row of the table, and the zero route for a socket.
	route  apiRoute
	socket bool
	// hook is a row only a server with the test hooks on mounts.
	hook bool
}

func (mount callerMount) name() string { return mount.method + " " + mount.pattern }

// writes is whether a call of the mount can change what a later call finds: every row but a GET
// the read class says writes nothing (readWritesNothing), which only its caller's own proof and
// the server's caches are written for, and no socket, whose upgrade writes nothing. One of those
// caches does change a later answer, the listener's answer such a GET stores, so each mount is
// sent once it has expired (expireListenerAnswer).
func (mount callerMount) writes() bool {
	return !mount.socket && (mount.method != http.MethodGet || mount.route.Read.Writes != readWritesNothing)
}

// sessionOf is the session send's path names in the mount's {session_id}, and "" where the
// pattern names none.
func (mount callerMount) sessionOf(send sweepSend) string {
	path, _, _ := strings.Cut(send.target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if segment == "{session_id}" && at < len(values) {
			if session, err := url.PathUnescape(values[at]); err == nil {
				return session
			}
		}
	}
	return ""
}

// callerMounts is every mount the table has rows for, in the route table's order with the test
// hooks on and then the two sockets, read from the code: each row of the table with the test
// hooks off or on, and each socket register mounts (sweepMounts).
func callerMounts(t *testing.T) []callerMount {
	t.Helper()
	table := sweepMounts(t)
	var mounts []callerMount
	for _, route := range readOnlyTable() {
		mount := callerMount{method: route.Method, pattern: route.Pattern, route: route}
		mount.hook = !slices.Contains(table.routes, mount.name())
		if mount.hook && !slices.Contains(table.hooks, mount.name()) {
			t.Fatalf("%s is a row of the table with the test hooks on that sweepMounts names neither a row nor a test hook", mount.name())
		}
		mounts = append(mounts, mount)
	}
	if len(mounts) != len(table.routes)+len(table.hooks) {
		t.Fatalf("the table with the test hooks on holds %d rows, and sweepMounts names %d rows and %d test hooks", len(mounts), len(table.routes), len(table.hooks))
	}
	for _, socket := range table.sockets {
		method, pattern, _ := strings.Cut(socket, " ")
		mounts = append(mounts, callerMount{method: method, pattern: pattern, socket: true})
	}
	return mounts
}

// callerReply is the parts of an answer the table holds: its status, the code of a refusal as
// the mount's version names it, and its WWW-Authenticate and Connection headers, each empty where
// the answer carries none.
type callerReply struct {
	status                      int
	code, challenge, connection string
}

// callerReplyOf is the parts the table holds of an answer of status with header and body. A
// refusal's code is read off the head of its body, where every refusal writes it (errorBody), so
// the refused upgrade of a socket, of whose body the dialer keeps the first kilobyte, names its
// code too. An answer below 400 has none: a member named code there is the resource's own.
func callerReplyOf(status int, header http.Header, body io.Reader) callerReply {
	reply := callerReply{status: status, challenge: header.Get("WWW-Authenticate"), connection: header.Get("Connection")}
	if status < http.StatusBadRequest {
		return reply
	}
	decoder := json.NewDecoder(body)
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return reply
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return reply
		}
		if name == "code" {
			if code, err := decoder.Token(); err == nil {
				reply.code, _ = code.(string)
			}
			return reply
		}
		var skipped json.RawMessage
		if err := decoder.Decode(&skipped); err != nil {
			return reply
		}
	}
	return reply
}

// leavesItsTarget is whether the answer says nothing was tried on the request's target: the
// request was not valid (400), its caller was refused (401, 403) or its target was not found for
// the caller (404). The next caller of a mount that writes is then sent the same target under a
// new Idempotency-Key, and after any other answer a target made fresh for it.
func (reply callerReply) leavesItsTarget() bool {
	switch reply.status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	}
	return false
}

// on is how the mount is called on world: request builds its valid request, a fresh target of
// its own for a write, and send carries a presented request to the server and answers what it
// answered. A row's request is its entry of sweepRequests, the request its control credential
// sends; the live socket's is its upgrade, and the document socket's the upgrade to the room of
// the private project's document. A socket is dialed on a listener of the world's handler, since
// an upgrade takes the connection over.
func (mount callerMount) on(t *testing.T, world *callerRigWorld) (request func(t *testing.T) sweepSend, send func(t *testing.T, request *http.Request) callerReply, daemon bool) {
	t.Helper()
	if !mount.socket {
		build, ok := sweepRequests()[mount.name()]
		if !ok {
			t.Fatalf("sweepRequests holds no request for %s", mount.name())
		}
		call := build(t, world.sweepWorld)
		return call.hidden, func(t *testing.T, request *http.Request) callerReply {
			t.Helper()
			response := world.serve(t, request)
			return callerReplyOf(response.Code, response.Header(), response.Body)
		}, call.control.who == world.targetDaemon.who
	}
	target := mount.pattern
	if mount.name() == sweepDocumentSocketPattern {
		target = strings.Replace(mount.pattern, "{room}", world.hidden.notes, 1)
	} else if mount.pattern != liveSocketPattern {
		t.Fatalf("register mounts the socket %s, which this test builds no upgrade for", mount.name())
	}
	listener := httptest.NewServer(world.handler)
	t.Cleanup(listener.Close)
	return func(*testing.T) sweepSend { return sweepSend{method: mount.method, target: target} },
		func(t *testing.T, request *http.Request) callerReply {
			t.Helper()
			conn, response, err := dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(listener.URL, "http")+request.URL.RequestURI(), request.Header)
			if conn != nil {
				_ = conn.Close()
			}
			if response == nil {
				t.Fatalf("the upgrade of %s got no answer: %v", mount.name(), err)
			}
			return callerReplyOf(response.StatusCode, response.Header, response.Body)
		}, false
}

// The kinds of refusal a row of the table states (callerMount.refusal).
const (
	refusalEarly   = "early"
	refusalLate    = "late"
	refusalNone    = "none"
	refusalUnknown = "unknown"
)

// callerRefusalRules is how each row's refusal was decided, which the table carries beside its
// rows. The base has no caller gate, so each kind is read off the check of the base's code that
// gives the answer, by the answer's status and code, the route's declaration and the caller's
// kind (callerMount.refusal), and off the part of a caller rule that takes that check over: the
// early part, which reads the credential alone, or the late part, which reads a session or an actor
// the body names.
var callerRefusalRules = map[string]string{
	refusalEarly: "The base refuses the caller for its credential alone, in a check that the early part of a caller rule takes over and " +
		"that reads nothing the request names in its query, its body or its path ids: every 401, which is optionalActor's refusal " +
		"of a caller that resolves to nobody (writeAuthenticationError, and the document socket's plain 401); 403 READ_ONLY_TOKEN, " +
		"AS_OF_TOKEN_NOT_SERVED and RESULTS_ONLY_TOKEN, and 403 APPROVE_ONLY_TOKEN on a route the approve list does not name " +
		"(refuseLimitedToken); 403 OAUTH_SCOPE_REQUIRED whose challenge names a scope the route declares (gateRouteScopes); 403 " +
		"SESSION_SCOPE on a route whose path names its one session and that declares no scope (withinSessionScope, on the raw path " +
		"value); the 403 a route of auth bearer gives a caller that presents no Authorization header (requireBearerCaller, and the " +
		"header checks of the reply, accept and handoff handlers); the 403 STEP_WRITER or ROLE_HOLDER_FORBIDDEN a Legion " +
		"daemon's route gives a person at a browser or a credential that holds person (isIssueDaemon); 403 " +
		"GOING_ASKER_NAMES_NOBODY on a going request, for a credential that names no author (goingAsker, which an author's rule " +
		"takes over); and 403 ACCESS_ACCOUNT_REQUIRED on an access answer's route, for every credential but a verified service " +
		"account that Deps.AccessAccounts lists (accessAnswerQuery, which the access account's rule takes over).",
	refusalLate: "The base refuses the caller behind the project check, in a check that the late part of a caller rule takes over: " +
		"once the body is read, for a session or an actor the body names, 403 SESSION_SCOPE on a route whose decoded body names " +
		"the sessions it writes into (gateV2Authorities); 403 ACTOR_SESSION_MISMATCH on a Legion daemon's route or a route of the " +
		"caller's own session (bearerSessionActor, for an actor that is not the session the credential proved); the 403 " +
		"STEP_WRITER or ROLE_HOLDER_FORBIDDEN a Legion daemon's route gives a credential that does not hold person (isIssueDaemon, " +
		"for the actor the body names); 403 FOLLOWER_FORBIDDEN on a follower's route, for a credential that holds no person " +
		"and acts as another session than the path's (askFollowerActor, which the follower rule takes over); and, reading no " +
		"body, 403 RESULTS_SCOPE_REQUIRED on the route a CI job writes a spec check's result with, for every credential but a " +
		"results token (recordSpecCheckResult, which the results token's rule takes over). Each of the last two waits for the " +
		"project check, which answers a credential of another project than the path's 403 PROJECT_SCOPE first, as at the base.",
	refusalNone: "No caller rule refuses the caller: every answer below 400; every answer of 400 and above but 401 and 403, which answers " +
		"the request or the item it names; and a 403 that a layer or a handler gives for a value the request names or the item it " +
		"finds, in a check that stays where the base makes it: 403 OAUTH_SCOPE_REQUIRED whose challenge names a scope the route " +
		"does not declare (an authority rule of gateV2Authorities, or a handler's check of one value); 403 APPROVE_ONLY_TOKEN on a " +
		"route the approve list names (gateApproveOnlyStates, gateApproveOnlyAskAnswer); 403 ACTOR_SESSION_MISMATCH on a route of " +
		"neither a daemon nor the caller's own session (the handler builds the actor it records); " + callerCodeList(callerItemRefusals) + ".",
	refusalUnknown: "The base refuses the caller with a 403 whose code none of these rules names, so the route's rule is the " +
		"implementer's to decide. Pass (b) fails each such row until the rule or the lists here state its check.",
}

// callerItemRefusals are the 403 codes a layer or a handler of the base gives for a value the
// request names or the item it finds, each with the check that gives it: no caller rule takes it
// over, and its row's refusal is none.
var callerItemRefusals = map[apicode.Code]string{
	apicode.ProjectScope:           "withinProjectScope, for an object of another project than the one the credential names",
	apicode.ProjectScopeDeployment: "withinProjectScope, for a write of the deployment's from a credential that names one project",
	apicode.NotAuthor:              "the handler's check that the caller is the author of the comment or the message, or the asking session of the ask",
	apicode.RetractionForbidden:    "the handler's check that the caller recorded the result, holds the claim of its issue or is a person",
	apicode.SearchRecordNotYours: "the opened hits' check that the caller is the owner of the search record the path names, a row the " +
		"handler has read",
}

// callerCodeList is each code of codes under its status, with its check, in the order of the
// codes' names.
func callerCodeList(codes map[apicode.Code]string) string {
	var listed []string
	for code, check := range codes {
		listed = append(listed, fmt.Sprintf("403 %s (%s)", cmp.Or(code.Name(), code.V1Name()), check))
	}
	slices.Sort(listed)
	return strings.Join(listed, "; ")
}

// refusal is how the base refused kind on the mount with reply, as callerRefusalRules says it;
// daemon is whether the mount is a Legion daemon's route, which its control credential says.
func (mount callerMount) refusal(kind capturedCaller, reply callerReply, daemon bool) string {
	switch {
	case reply.status < http.StatusBadRequest:
		return refusalNone
	case reply.status == http.StatusUnauthorized:
		return refusalEarly
	case reply.status != http.StatusForbidden:
		return refusalNone
	}
	route := mount.route
	answers := func(code apicode.Code) bool {
		name, _, answered := codePair(cmp.Or(route.Version, apiV1), code)
		return answered && name == reply.code
	}
	ownSession := addressesOneSession(route) || addressesSessions(route.Body)
	switch {
	case answers(apicode.ReadOnlyToken), answers(apicode.AsOfTokenNotServed), answers(apicode.ResultsOnlyToken):
		return refusalEarly
	case answers(apicode.ApproveOnlyToken):
		if route.ApproveOnly {
			return refusalNone
		}
		return refusalEarly
	case answers(apicode.OAuthScopeRequired):
		if slices.ContainsFunc(route.Caller.scopes(), func(scope string) bool { return reply.challenge == insufficientScopeChallenge(scope) }) {
			return refusalEarly
		}
		return refusalNone
	case answers(apicode.SessionScope):
		switch {
		case addressesOneSession(route) && len(route.Caller.scopes()) == 0:
			return refusalEarly
		case addressesSessions(route.Body):
			return refusalLate
		}
		return refusalUnknown
	case answers(apicode.ActorSessionMismatch):
		if daemon || ownSession {
			return refusalLate
		}
		return refusalNone
	case daemon && (answers(apicode.StepWriter) || answers(apicode.RoleHolderForbidden)):
		if kind.person {
			return refusalEarly
		}
		return refusalLate
	case route.Caller.Kind == callerBearer && !kind.bearer:
		return refusalEarly
	case route.Caller.Kind == callerAuthor && answers(route.Caller.Refusal),
		route.Caller.Kind == callerAccessAccount && answers(route.Caller.Refusal):
		return refusalEarly
	case route.Caller.Kind == callerResultsToken && answers(route.Caller.Refusal),
		route.Caller.Kind == callerFollower && answers(route.Caller.Refusal):
		return refusalLate
	}
	for code := range callerItemRefusals {
		if answers(code) {
			return refusalNone
		}
	}
	return refusalUnknown
}

// callerAnswer is one row of the table: what one kind of caller is answered on one mount of one
// server.
type callerAnswer struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	// Hooks and LegionStatusScope are the server's two settings, each on or off.
	Hooks             string `json:"hooks"`
	Caller            string `json:"caller"`
	LegionStatusScope string `json:"legion_status_scope"`
	Status            int    `json:"status"`
	// Code, WWWAuthenticate and Connection are left out of a row whose answer carries none.
	Code            string `json:"code,omitempty"`
	WWWAuthenticate string `json:"www_authenticate,omitempty"`
	Connection      string `json:"connection,omitempty"`
	// Refusal is how the base refused the caller (callerRefusalRules). It is the capture's
	// reading of the answer, and no part of the answer a later tree is held to.
	Refusal string `json:"refusal"`
}

// callerRow names a row: its mount, its server and its caller.
type callerRow struct{ pattern, method, hooks, caller, legionStatusScope string }

func (answer callerAnswer) row() callerRow {
	return callerRow{answer.Pattern, answer.Method, answer.Hooks, answer.Caller, answer.LegionStatusScope}
}

// answered is the answer's four parts in words.
func (answer callerAnswer) answered() string {
	text := fmt.Sprintf("%d %s", answer.Status, cmp.Or(answer.Code, "with no code"))
	if answer.WWWAuthenticate != "" {
		text += ", WWW-Authenticate: " + answer.WWWAuthenticate
	}
	if answer.Connection != "" {
		text += ", Connection: " + answer.Connection
	}
	return text
}

// callerAnswers is the table as its file holds it.
type callerAnswers struct {
	BaseCommit string `json:"base_commit"`
	Command    string `json:"command"`
	// Callers is each kind of caller by its id, in the order a mount is sent them, and Refusal
	// how each kind of refusal was decided.
	Callers []callerEntry     `json:"callers"`
	Refusal map[string]string `json:"refusal"`
	// Rows are sorted by pattern, method, hooks, caller and then LegionStatusScope, one to a
	// line.
	Rows []callerAnswer `json:"rows"`
}

type callerEntry struct {
	ID   string `json:"id"`
	What string `json:"what"`
}

// write writes the table to callerAnswersPath: its head indented, and its rows sorted and one to
// a line, so a row that changes is one line of a diff.
func (table callerAnswers) write(t *testing.T) {
	t.Helper()
	slices.SortFunc(table.Rows, func(a, b callerAnswer) int {
		return cmp.Or(cmp.Compare(a.Pattern, b.Pattern), cmp.Compare(a.Method, b.Method), cmp.Compare(a.Hooks, b.Hooks),
			cmp.Compare(a.Caller, b.Caller), cmp.Compare(a.LegionStatusScope, b.LegionStatusScope))
	})
	line := func(value any) []byte {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %T for %s: %v", value, callerAnswersPath, err)
		}
		return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
	}
	var file bytes.Buffer
	fmt.Fprintf(&file, "{\n  \"base_commit\": %s,\n  \"command\": %s,\n  \"callers\": [\n", line(table.BaseCommit), line(table.Command))
	for at, entry := range table.Callers {
		fmt.Fprintf(&file, "    %s%s\n", line(entry), callerComma(at, len(table.Callers)))
	}
	file.WriteString("  ],\n  \"refusal\": {\n")
	kinds := []string{refusalEarly, refusalLate, refusalNone, refusalUnknown}
	for at, kind := range kinds {
		fmt.Fprintf(&file, "    %s: %s%s\n", line(kind), line(table.Refusal[kind]), callerComma(at, len(kinds)))
	}
	file.WriteString("  },\n  \"rows\": [\n")
	for at, row := range table.Rows {
		fmt.Fprintf(&file, "%s%s\n", line(row), callerComma(at, len(table.Rows)))
	}
	file.WriteString("  ]\n}\n")
	if err := os.WriteFile(callerAnswersPath, file.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", callerAnswersPath, err)
	}
}

// callerComma is the comma after the member at of count members, and nothing after the last.
func callerComma(at, count int) string {
	if at == count-1 {
		return ""
	}
	return ","
}

// readCallerAnswers reads the table from callerAnswersPath.
func readCallerAnswers(t *testing.T) callerAnswers {
	t.Helper()
	raw, err := os.ReadFile(callerAnswersPath)
	if err != nil {
		t.Fatalf("read the table of the base's answers: %v; capture it at the base with: %s", err, callerAnswersCommand)
	}
	var table callerAnswers
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&table); err != nil {
		t.Fatalf("decode %s: %v", callerAnswersPath, err)
	}
	return table
}

// callerRun is one run of the test over every mount: in capture, the answers it got, and
// otherwise the table's rows, which of them an answer was held to, and each pass's failures and
// counts.
type callerRun struct {
	rig     *callerRig
	capture bool
	mu      sync.Mutex
	got     []callerAnswer
	want    map[callerRow]callerAnswer
	held    map[callerRow]bool
	// failures and counts are each pass's, by its name (callerPasses).
	failures map[string][]string
	counts   map[string]map[string]int
}

// The passes of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit, each a subtest of that name
// once every mount has been sent.
const (
	passBase      = "pass (a): each answer is the base's"
	passProbes    = "pass (b): the caller gate's probe and the handler's"
	passMalformed = "pass (c): a refused caller's malformed query, body and path id"
	passOwners    = "pass (d): own sessions and Legion daemons"
)

var callerPasses = []string{passBase, passProbes, passMalformed, passOwners}

// fail records a failure of pass, which its subtest reports.
func (run *callerRun) fail(pass, format string, args ...any) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.failures[pass] = append(run.failures[pass], fmt.Sprintf(format, args...))
}

// count counts one send pass judged, under label.
func (run *callerRun) count(pass, label string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.counts[pass] == nil {
		run.counts[pass] = map[string]int{}
	}
	run.counts[pass][label]++
}

// answers sends mount's valid request on world, served as server names, as each kind of caller
// in turn, and takes each answer (take), once the listener's answer the world stores has expired
// (expireListenerAnswer). A mount that writes is sent a target made fresh for each caller that
// follows an answer which may have changed the last one (leavesItsTarget), so no caller finds what
// another's call changed. Outside capture each request goes through the mount's probe chain first
// (callerMount.probed, probeKind), which writes nothing, so the real chain then finds what the
// probe chain found; and on a server with Deps.LegionStatusScope on, a Legion daemon's route is
// sent the person's token and the shared token through the probe chain alone, since the table
// holds no row of them there (pass (d)).
func (run *callerRun) answers(t *testing.T, world *callerRigWorld, server callerServer, mount callerMount) {
	t.Helper()
	world.expireListenerAnswer(t)
	request, send, daemon := mount.on(t, world)
	var chain http.Handler
	if !run.capture {
		chain = mount.probed(world, run.rig.probe)
	}
	var built sweepSend
	untouched := false
	for _, kind := range capturedCallers {
		captured := !server.legionStatusScope || kind.daemon
		owned := !run.capture && mount.ownersSend(server, kind)
		if !captured && !owned {
			continue
		}
		if untouched {
			built = callerRekeyed(built)
		} else {
			built = request(t)
		}
		answer := callerAnswer{
			Method: mount.method, Pattern: mount.pattern, Hooks: callerSetting(server.hooks), Caller: kind.id,
			LegionStatusScope: callerSetting(server.legionStatusScope),
		}
		if chain != nil {
			run.probeKind(t, world, chain, server, mount, kind, built, captured, answer.row())
		}
		if !captured {
			untouched = true
			continue
		}
		reply := send(t, kind.present(t, world, mount, built))
		untouched = !mount.writes() || reply.leavesItsTarget()
		answer.Status, answer.Code, answer.WWWAuthenticate, answer.Connection = reply.status, reply.code, reply.challenge, reply.connection
		answer.Refusal = mount.refusal(kind, reply, daemon)
		run.take(t, answer)
	}
}

// expireListenerAnswer makes the listener's answer world stores (route_roster) one past its
// expires_at. A GET that writes nothing stores a fresh one where it reads who is running (an
// agents list, an issue's routes, the inbox: readRouteRoster), and until routeRosterTTL has passed
// the session content rule judges each session the answer lists by the projects listed for it
// (access.SessionContentClause). sweepTargetSession's files then answer 200 to a credential that
// lists sweepTarget alone, which a world with no fresh answer answers 404: there the rule judges
// the session by rlsOwner, the person it is tied to, who sees sweepHush too. So every mount is
// sent on an expired answer, whichever mounts its world was sent before it and however soon.
func (w *callerRigWorld) expireListenerAnswer(t *testing.T) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), `update route_roster set expires_at = now() - interval '1 minute'`); err != nil {
		t.Fatalf("expire the stored listener answer: %v", err)
	}
}

// callerRekeyed is send under a new Idempotency-Key where it carries one, so a target sent again
// is no repeat of the request before it.
func callerRekeyed(send sweepSend) sweepSend {
	if send.header.Get(contracts.IdempotencyKeyHeader) == "" {
		return send
	}
	send.header = send.header.Clone()
	send.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return send
}

// take keeps got for the table in capture. Otherwise it holds got to its row of the table: the
// status, the code, the WWW-Authenticate header and the Connection header, each or its absence
// (pass (a)); a row whose answer a decided leak fix changes is held to the decided answer
// (answersFixedByDecision) instead.
func (run *callerRun) take(t *testing.T, got callerAnswer) {
	t.Helper()
	run.mu.Lock()
	if run.capture {
		run.got = append(run.got, got)
		run.mu.Unlock()
		return
	}
	want, ok := run.want[got.row()]
	if ok {
		run.held[got.row()] = true
	}
	run.mu.Unlock()
	where := got.where()
	decided, fixed := answersFixedByDecision[got.row()]
	switch {
	case !ok:
		run.fail(passBase, "%s answered %s, and %s holds no row for it: a mount or a caller the table was not captured with", where, got.answered(), callerAnswersPath)
	case fixed && (got.Status != decided.status || got.Code != decided.code):
		run.fail(passBase, "%s answered %s, and the leak fix %s answers it %d %s where the base answered %s",
			where, got.answered(), decided.decision, decided.status, cmp.Or(decided.code, "with no code"), want.answered())
	case !fixed && !got.reply().same(want):
		run.fail(passBase, "%s answered %s, and the base answered %s", where, got.answered(), want.answered())
	default:
		run.count(passBase, want.Refusal)
	}
}

// decidedAnswer is the answer a decided leak fix gives a row of the table in place of the base's,
// and the decision that made it.
type decidedAnswer struct {
	status   int
	code     string
	decision string
}

// answersFixedByDecision are the rows of the table whose answer a leak fix changes, a leak the
// sweep found at the base, each with its decided answer. The table keeps the base's answer, as
// captured. A workload's service-account token names a service and sees no private project, so the
// base refused its going question of the sweep's private project 404, where its question of a key
// no project holds is recorded 201: the leak fix records both alike.
var answersFixedByDecision = map[callerRow]decidedAnswer{
	{"/api/v1/going/requests", http.MethodPost, "off", "service-account", "off"}: {http.StatusCreated, "", goingDecision},
	{"/api/v2/going-requests", http.MethodPost, "off", "service-account", "off"}: {http.StatusCreated, "", goingDecision},
}

// goingDecision is the leak fix that records a going question of a project its asker may not see
// as one of a key no project holds.
const goingDecision = "that records a going question of a project its asker may not see as one of a key no project holds"

// where names the row's mount, caller and server in words.
func (answer callerAnswer) where() string {
	return fmt.Sprintf("%s %s as %s, on a server with test hooks %s and LegionStatusScope %s",
		answer.Method, answer.Pattern, answer.Caller, answer.Hooks, answer.LegionStatusScope)
}

// reply is the parts of the row's answer the table holds.
func (answer callerAnswer) reply() callerReply {
	return callerReply{status: answer.Status, code: answer.Code, challenge: answer.WWWAuthenticate, connection: answer.Connection}
}

// same is whether reply is want's answer: its status, its code, its WWW-Authenticate and its
// Connection header, each or its absence.
func (reply callerReply) same(want callerAnswer) bool {
	return reply == want.reply()
}

// callerProbeHeader carries the id of a request sent through a probe chain (callerMount.probed),
// under which the chain's probes tell the run what the request passed. The real chain is sent
// none, and its layers tell nothing.
const callerProbeHeader = "X-Caller-Probe"

// callerSeen is what one request sent through a probe chain passed: each layer that told the
// server's chain probe (chainLayer: the caller gate admitting it, a layer reading its query or its
// body, the id resolver), and whether the handler's probe ran in place of the mount's handler.
type callerSeen struct {
	layers  uint8
	handler bool
}

func (seen callerSeen) passed(layer chainLayer) bool { return seen.layers&(1<<layer) != 0 }

// callerLayerNames names each layer that tells the chain probe, for a failure's words.
var callerLayerNames = map[chainLayer]string{
	chainCallerGate: "the caller gate", chainQuery: "a query layer", chainBody: "a body decoder", chainIDs: "the id resolver",
}

// String names what the request passed, in words.
func (seen callerSeen) String() string {
	var passed []string
	for layer, name := range callerLayerNames {
		if seen.passed(layer) {
			passed = append(passed, name)
		}
	}
	slices.Sort(passed)
	if seen.handler {
		passed = append(passed, "the handler's probe")
	}
	if len(passed) == 0 {
		return "no probe ran"
	}
	return "it passed " + strings.Join(passed, ", ")
}

// callerProbe is pass (b)'s two probes: the server's chain probe (server.chainProbe, which a
// world's server tells as a request passes the caller gate and each layer that names itself), and
// the handler's probe, which stands in for a mount's handler on its probe chain (handler). Each
// records what a request passed under its id (callerProbeHeader).
type callerProbe struct {
	ids  atomic.Int64
	mu   sync.Mutex
	seen map[string]callerSeen
}

func (p *callerProbe) layer(r *http.Request, layer chainLayer) {
	id := r.Header.Get(callerProbeHeader)
	if id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := p.seen[id]
	seen.layers |= 1 << layer
	p.seen[id] = seen
}

// handler is the handler's probe: it records that it ran and answers 204, writing nothing.
func (p *callerProbe) handler(w http.ResponseWriter, r *http.Request) {
	if id := r.Header.Get(callerProbeHeader); id != "" {
		p.mu.Lock()
		seen := p.seen[id]
		seen.handler = true
		p.seen[id] = seen
		p.mu.Unlock()
	}
	w.WriteHeader(http.StatusNoContent)
}

// take is what the request of id passed, once it has been answered.
func (p *callerProbe) take(id string) callerSeen {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := p.seen[id]
	delete(p.seen, id)
	return seen
}

// probed is the mount's own chain on world's server, as register builds it (routeHandler,
// liveSocketHandler, docSocketHandler), with the handler, or the socket's upgrade, replaced by the
// probe's handler, as read_only_token_test.go replaces it, on a mux of its own so the path's values
// reach every layer.
func (mount callerMount) probed(world *callerRigWorld, probe *callerProbe) http.Handler {
	mux := http.NewServeMux()
	switch {
	case !mount.socket:
		route := mount.route
		route.Handler = probe.handler
		mux.HandleFunc(mount.name(), world.served.routeHandler(route))
	case mount.pattern == liveSocketPattern:
		mux.Handle(mount.name(), world.served.liveSocketHandler(world.served.withViewer(probe.handler)))
	default:
		mux.Handle(mount.name(), world.served.docSocketHandler(probe.handler))
	}
	return mux
}

// rule is the mount's caller rule: its row's, or its socket's declaration's (socketMounts).
func (mount callerMount) rule() callerRule {
	if mount.socket {
		return declaredSocket(mount.pattern).Caller
	}
	return mount.route.Caller
}

// refusalName is code as the mount's version names it.
func (mount callerMount) refusalName(code apicode.Code) string {
	name, _, _ := codePair(cmp.Or(mount.route.Version, apiV1), code)
	return name
}

// ownersSend is whether pass (d) sends kind to the mount on server: each route whose rule is
// callerOwnSession or callerFollower as its own session, another session and a personal token, which proves none,
// on a server with Deps.LegionStatusScope off; and each route whose rule is callerLegionDaemon or
// callerRoleHolderDaemon as its project's daemon, another project's daemon, a person's token and
// the shared token, with the setting off and on.
func (mount callerMount) ownersSend(server callerServer, kind capturedCaller) bool {
	switch mount.rule().Kind {
	case callerOwnSession, callerFollower:
		return !server.legionStatusScope && slices.Contains([]string{"session-own", "session-other", "personal-person"}, kind.id)
	case callerLegionDaemon, callerRoleHolderDaemon:
		return slices.Contains([]string{"daemon", "daemon-other", "personal-person", "shared"}, kind.id)
	}
	return false
}

// probe sends send as kind through the mount's probe chain, under an Idempotency-Key of its own
// where it carries one, so no key the real chain is sent next is claimed, and under an id of its
// own, and answers what the chain answered and what the request passed.
func (run *callerRun) probe(t *testing.T, world *callerRigWorld, chain http.Handler, mount callerMount, kind capturedCaller, send sweepSend) (callerReply, callerSeen) {
	t.Helper()
	id := strconv.FormatInt(run.rig.probe.ids.Add(1), 10)
	send = callerRekeyed(send)
	send.header = send.header.Clone()
	if send.header == nil {
		send.header = http.Header{}
	}
	send.header.Set(callerProbeHeader, id)
	request := kind.present(t, world, mount, send)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		chain.ServeHTTP(response, request)
		answered <- response
	}()
	response := testwait.Receive(t, request.Method+" "+request.URL.String()+" to answer through its probe chain", answered)
	return callerReplyOf(response.Code, response.Header(), response.Body), run.rig.probe.take(id)
}

// probeKind sends built as kind through the mount's probe chain and judges what it passed: pass
// (b) against the row of the table the real chain's answer is held to, pass (c) with the request
// made malformed where that row is a refusal of the caller rule, and pass (d) where the mount's
// rule and the kind are ones it sends (ownersSend).
func (run *callerRun) probeKind(t *testing.T, world *callerRigWorld, chain http.Handler, server callerServer, mount callerMount, kind capturedCaller, built sweepSend, captured bool, row callerRow) {
	t.Helper()
	reply, seen := run.probe(t, world, chain, mount, kind, built)
	where := callerAnswer{Method: row.method, Pattern: row.pattern, Hooks: row.hooks, Caller: row.caller, LegionStatusScope: row.legionStatusScope}.where()
	want, held := callerAnswer{}, false
	if captured {
		want, held = run.want[row]
	}
	if held {
		run.judgeProbes(where, mount, want, reply, seen)
		run.judgeMalformed(t, world, chain, where, mount, kind, built, want, seen)
	}
	if mount.ownersSend(server, kind) {
		run.judgeOwners(where, server, mount, kind, want, held, reply, seen)
	}
}

// judgeProbes is pass (b) for one row: a caller refused at or before the caller gate at the base
// (early) reaches neither probe; one refused by a late part of its rule (late) passes the gate's
// and not the handler's; and one its rule admits (none) passes the gate's, but on a route of
// callerNone, which mounts no gate, and the handler's unless a layer after the gate answered,
// which answers as the base did. A row refused by a check no rule and no list of
// callerRefusalRules states (unknown) fails: who may call its route is undecided. Each refusal
// answers through the probe chain as the base did.
func (run *callerRun) judgeProbes(where string, mount callerMount, want callerAnswer, reply callerReply, seen callerSeen) {
	gate := seen.passed(chainCallerGate)
	switch want.Refusal {
	case refusalEarly:
		if gate || seen.handler {
			run.fail(passProbes, "%s was refused at or before the caller gate at the base (%s), and through the probe chain %s", where, want.answered(), seen)
		}
	case refusalLate:
		if !gate || seen.handler {
			run.fail(passProbes, "%s was refused by a late part of its rule at the base (%s), and through the probe chain %s: want the caller gate and not the handler's probe", where, want.answered(), seen)
		}
	case refusalNone:
		if mount.rule().Kind != callerNone && !gate {
			run.fail(passProbes, "%s was admitted by its rule at the base (%s), and through the probe chain %s: the caller gate's probe did not run", where, want.answered(), seen)
		}
	case refusalUnknown:
		run.fail(passProbes, "%s was refused at the base (%s) by a check that no caller rule and no list of callerRefusalRules states, and through the probe chain %s: state the route's rule, or class the check",
			where, want.answered(), seen)
	}
	if !seen.handler && !reply.same(want) {
		run.fail(passProbes, "%s answered %d %s through the probe chain before its handler, and the base answered %s", where, reply.status, cmp.Or(reply.code, "with no code"), want.answered())
	}
	run.count(passProbes, want.Refusal)
}

// callerMalformedQuery spoils a request's query twice: an as_of that does not decode, which the
// as_of gate refuses, and a key no route declares, which the decoder refuses. callerMalformedBody
// is a JSON body that ends before its first member's value, and callerMalformedID a path id
// written short, which the id resolver would look up.
const (
	callerMalformedQuery = asOfParameter + "=%zz&zz_undeclared=1"
	callerMalformedBody  = `{"malformed": `
	callerMalformedID    = "deadbeef"
)

// callerMalformed is one request made malformed, and which part of it was.
type callerMalformed struct {
	part, what string
	send       sweepSend
}

// malformed is send made malformed each way a layer inside the caller gate reads a request: its
// query (callerMalformedQuery), its body (callerMalformedBody) and a path id (callerMalformedID, in
// the pattern's {id}, else its {block_id}, else its first wildcard). A pattern with no wildcard
// holds no path id, and that send is left out.
func (mount callerMount) malformed(send sweepSend) []callerMalformed {
	path, query, queried := strings.Cut(send.target, "?")
	spoiledQuery := send
	spoiledQuery.target = path + "?" + callerMalformedQuery
	if queried && query != "" {
		spoiledQuery.target += "&" + query
	}
	spoiledBody := send
	spoiledBody.body, spoiledBody.raw, spoiledBody.contentType = nil, []byte(callerMalformedBody), "application/json"
	variants := []callerMalformed{
		{"query", "a malformed query, " + callerMalformedQuery, spoiledQuery},
		{"body", "a malformed body, " + callerMalformedBody, spoiledBody},
	}
	segments, values := strings.Split(mount.pattern, "/"), strings.Split(path, "/")
	at := -1
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") || strings.HasSuffix(segment, "...}") || index >= len(values) {
			continue
		}
		if at < 0 || segment == "{id}" || (segment == "{block_id}" && segments[at] != "{id}") {
			at = index
		}
	}
	if at >= 0 {
		values[at] = callerMalformedID
		spoiledID := send
		spoiledID.target = strings.Join(values, "/")
		if queried {
			spoiledID.target += "?" + query
		}
		variants = append(variants, callerMalformed{"path id", "a malformed path id, " + segments[at] + " " + callerMalformedID, spoiledID})
	}
	return variants
}

// judgeMalformed is pass (c) for one row. A caller refused at or before the caller gate at the
// base (early) sends its request made malformed each way (malformed): each is answered the
// caller's refusal, and no layer that reads the query, the body or a path id, and no handler,
// ran. A caller only a late part of its rule refuses (late) was refused after a body decoder ran
// and before the handler (seen, its valid request's), and its request with a malformed body is
// answered 400 by that decoder. The results token's rule is late and reads no body
// (gateCallerRuleLate): a caller it refuses was refused with no body decoder run, and its request
// with a malformed body is answered the same refusal.
func (run *callerRun) judgeMalformed(t *testing.T, world *callerRigWorld, chain http.Handler, where string, mount callerMount, kind capturedCaller, built sweepSend, want callerAnswer, seen callerSeen) {
	t.Helper()
	switch want.Refusal {
	case refusalEarly:
		for _, variant := range mount.malformed(built) {
			reply, spoiled := run.probe(t, world, chain, mount, kind, variant.send)
			if spoiled.layers != 0 || spoiled.handler {
				run.fail(passMalformed, "%s with %s, a caller refused before its request is read: %s, want no probe", where, variant.what, spoiled)
			}
			if reply.status != want.Status || reply.code != want.Code {
				run.fail(passMalformed, "%s with %s answered %d %s, want the caller's refusal, %s", where, variant.what, reply.status, cmp.Or(reply.code, "with no code"), want.answered())
			}
			run.count(passMalformed, "refused early, with a malformed "+variant.part)
		}
	case refusalLate:
		if mount.rule().Kind == callerResultsToken {
			if seen.passed(chainBody) || seen.handler {
				run.fail(passMalformed, "%s was refused by the results token's rule, which reads no body (%s), and %s: want no body decoder and not the handler", where, want.answered(), seen)
			}
			spoiled := built
			spoiled.body, spoiled.raw, spoiled.contentType = nil, []byte(callerMalformedBody), "application/json"
			reply, body := run.probe(t, world, chain, mount, kind, spoiled)
			if reply.status != want.Status || reply.code != want.Code || body.passed(chainBody) || body.handler {
				run.fail(passMalformed, "%s with a malformed body answered %d %s and %s: want the caller's refusal, %s, with no body decoder and not the handler",
					where, reply.status, cmp.Or(reply.code, "with no code"), body, want.answered())
			}
			run.count(passMalformed, "refused late with no body read, valid and with a malformed body")
			return
		}
		if !seen.passed(chainBody) || seen.handler {
			run.fail(passMalformed, "%s was refused by a late part of its rule (%s), and %s: want a body decoder and not the handler", where, want.answered(), seen)
		}
		spoiled := built
		spoiled.body, spoiled.raw, spoiled.contentType = nil, []byte(callerMalformedBody), "application/json"
		reply, body := run.probe(t, world, chain, mount, kind, spoiled)
		if reply.status != http.StatusBadRequest || !body.passed(chainBody) || body.handler {
			run.fail(passMalformed, "%s with a malformed body answered %d %s and %s: want the body decoder's 400 and not the handler", where, reply.status, cmp.Or(reply.code, "with no code"), body)
		}
		run.count(passMalformed, "refused late, valid and with a malformed body")
	}
}

// judgeOwners is pass (d) for one send: what the rule of a route of the caller's own session or
// of a Legion daemon decides for kind, through the probe chain. The rows the table holds of these
// sends answer as the base did (want, held); the person's token and the shared token on a daemon's
// route with Deps.LegionStatusScope on are rows it holds none of, and the base's answer for them
// is read off putIssueRoleHoldersFrom and requireIssueDaemon at the base: with the setting on, a
// publication of role holders is refused every credential but a daemon's own broker token, 403
// ROLE_HOLDER_FORBIDDEN, and the steps and plans do not read the setting. On a follower's route
// (FOLLOWER_FORBIDDEN) another session is refused by the late part, behind the project check,
// where the base refused it FOLLOWER_FORBIDDEN, and is otherwise answered as the base answered it
// before it judged the session: a /api/v1 route's 415 for a request that sends no JSON body.
func (run *callerRun) judgeOwners(where string, server callerServer, mount callerMount, kind capturedCaller, want callerAnswer, held bool, reply callerReply, seen callerSeen) {
	rule := mount.rule()
	gate, body, handler := seen.passed(chainCallerGate), seen.passed(chainBody), seen.handler
	refused := func(code apicode.Code) bool {
		return reply.status == http.StatusForbidden && reply.code == mount.refusalName(code)
	}
	var verdict string
	var ok bool
	switch {
	case rule.Kind == callerFollower && kind.id == "session-other":
		if held && want.Code == mount.refusalName(rule.Refusal) {
			verdict = "refused by the late part with the rule's code: its token proves another session than the path names, and it holds no person"
			ok = gate && !handler && refused(rule.Refusal)
			break
		}
		verdict = "answered as the base answered it before it judged the session"
		ok = gate && (handler || held && reply.same(want))
	case rule.Kind == callerOwnSession && kind.id == "session-other":
		verdict = "refused by the early part, 403 SESSION_SCOPE: its token proves another session than the path names"
		ok = !gate && !handler && refused(apicode.SessionScope)
	case rule.Kind == callerOwnSession, rule.Kind == callerFollower:
		verdict = "admitted: its token proves the session the path names, or it proves none and names it in its body"
		ok = gate && (handler || held && reply.same(want))
	case kind.id == "daemon":
		verdict = "admitted: the issue's project's daemon, on its own broker token"
		ok = gate && handler
	case kind.id == "daemon-other":
		verdict = "admitted by the early part, since it holds no person, and refused the private project by the project check before the late part reads its body, as the base refused it"
		ok = gate && !body && !handler && held && reply.same(want)
	case kind.id == "personal-person":
		verdict = "refused by the early part with the rule's code, since it holds person"
		ok = !gate && !handler && refused(rule.Refusal)
	case server.legionStatusScope && rule.Kind == callerRoleHolderDaemon:
		verdict = "refused by the late part, 403 ROLE_HOLDER_FORBIDDEN: with the setting on only a daemon's own broker token publishes"
		ok = gate && body && !handler && refused(rule.Refusal)
	default:
		verdict = "admitted: it acts for no person, and its body names the daemon's session"
		ok = gate && body && handler
	}
	if !ok {
		run.fail(passOwners, "%s, whose rule is %s: want %s; answered %d %s, and %s", where, rule.Kind, verdict, reply.status, cmp.Or(reply.code, "with no code"), seen)
	}
	run.count(passOwners, fmt.Sprintf("%s as %s, LegionStatusScope %s", rule.Kind, kind.id, callerSetting(server.legionStatusScope)))
}

// TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit holds every mount to the answer the base gives
// each kind of caller, and to its caller rule, which the router enforces before the handler. The
// mounts are read from the code (callerMounts): each row of the route table, the test hooks among
// them, and the two sockets. Each is sent its valid request, the one its entry of sweepRequests
// builds for its control credential, as each kind of caller (capturedCallers), on a server that
// mounts it, a test hook on one with the test hooks on and every other mount on one with them off,
// and as each Legion daemon on such a server with Deps.LegionStatusScope on too (callerServers).
// Once every mount has been sent, each pass is a subtest of its own:
//
//   - (a) Each answer's status, code, WWW-Authenticate and Connection must be its row's of
//     testdata/caller_answers_base.json; a mount or a caller with no row fails, and so does a row
//     no answer was held to. The rows the base's own tests assert must hold (requireTheBaseRows).
//   - (b) Each request goes through the mount's own chain with its handler replaced by a probe
//     (callerMount.probed), and the server's chain probe tells which layers it passed
//     (callerProbe): the caller gate's probe and the handler's, judged against the row's refusal
//     (judgeProbes).
//   - (c) Each caller the early part of its rule refuses sends its request with a malformed query,
//     a malformed body and a malformed path id, and is answered its refusal with no layer that
//     reads them run; a caller only a late part refuses is refused after the body decoder ran
//     (judgeMalformed).
//   - (d) Each route of the caller's own session and each route of a Legion daemon is sent the
//     callers whose answers its rule decides, with Deps.LegionStatusScope on and off for a
//     daemon's (judgeOwners).
//
// Pass (b) fails every row whose refusal is unknown, a refusal no caller rule and no list of
// callerRefusalRules states, and the test names in its output each row answered the code its
// route's rule names (callerRule.Refusal) with the part of the rule that refuses it. The table's
// head must name callerAnswersBaseCommit and state callerRefusalRules, so the rows' classes and
// the words that decide them cannot drift apart.
//
// With -capture-caller-answers the test writes that table from the answers it gets, with the
// kind of each refusal (callerRefusalRules), and the bodies GET /api/v1 and GET /api/v2 answer
// with the test hooks off and on (callerRouteIndexPath), and judges no pass but the base's rows.
// The table is the base's only where the tree's product code is: it names the base's commit and
// the command.
//
// No call changes what another mount's call finds: a mount that writes has a world of its own
// for each server, a clone of sweep-full, the mounts that write nothing share one
// (callerMount.writes), and each mount is sent once the listener's answer a read before it may
// have stored has expired (expireListenerAnswer). One world a lane for the writes too, each
// write's target made fresh, was measured and is slower: the world grows with every write, and
// its issue creates and searches slow until their statements time out. The mounts are dealt to as
// many lanes as go test runs tests at once (callerLanesFor), and each lane sends its mounts one
// after another.
func TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit(t *testing.T) {
	t.Parallel()
	began := time.Now()
	mounts := callerMounts(t)
	run := &callerRun{rig: newCallerRig(t), capture: *captureCallerAnswers, failures: map[string][]string{}, counts: map[string]map[string]int{}}
	if !run.capture {
		run.want, run.held = map[callerRow]callerAnswer{}, map[callerRow]bool{}
		table := readCallerAnswers(t)
		if table.BaseCommit != callerAnswersBaseCommit {
			t.Errorf("%s names base %s, and the table is captured at %s (callerAnswersBaseCommit)", callerAnswersPath, table.BaseCommit, callerAnswersBaseCommit)
		}
		if !maps.Equal(table.Refusal, callerRefusalRules) {
			t.Errorf("%s's head states the kinds of refusal as %q, and callerRefusalRules as %q: write the head from callerRefusalRules",
				callerAnswersPath, table.Refusal, callerRefusalRules)
		}
		for _, row := range table.Rows {
			if _, twice := run.want[row.row()]; twice {
				t.Fatalf("%s holds two rows for %+v", callerAnswersPath, row.row())
			}
			run.want[row.row()] = row
		}
	}
	lanes := callerLanesFor(len(mounts))
	// The lanes run inside one subtest, which ends only once every lane has, so the test's time
	// is the run's (TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter).
	t.Run("lanes", func(t *testing.T) {
		for lane := range lanes {
			t.Run(fmt.Sprintf("lane %d of %d", lane+1, lanes), func(t *testing.T) {
				t.Parallel()
				run.lane(t, mounts, lane, lanes)
			})
		}
	})
	if t.Failed() {
		return
	}

	var rows []callerAnswer
	if run.capture {
		rows = run.got
		callerAnswers{
			BaseCommit: callerAnswersBaseCommit, Command: callerAnswersCommand, Refusal: callerRefusalRules, Rows: rows,
			Callers: callerEntries(),
		}.write(t)
		run.captureRouteIndexes(t)
		requireTheBaseRows(t, rows)
		t.Logf("%s", callerTally(rows, lanes, time.Since(began), run.rig))
		return
	}
	var unheld []string
	for name, row := range run.want {
		rows = append(rows, row)
		if !run.held[name] {
			unheld = append(unheld, row.where())
		}
	}
	t.Logf("%s", callerTally(rows, lanes, time.Since(began), run.rig))
	for _, pass := range callerPasses {
		t.Run(pass, func(t *testing.T) {
			if pass == passBase {
				if len(unheld) > 0 {
					slices.Sort(unheld)
					t.Errorf("%d rows of %s name a mount or a caller that no answer was held to: nothing serves the mount, or no caller is of the kind:\n\t%s",
						len(unheld), callerAnswersPath, strings.Join(unheld, "\n\t"))
				}
				requireTheBaseRows(t, rows)
			}
			if pass == passProbes {
				t.Logf("answered the code of their route's caller rule, by the part of the rule that refuses them: %s", callerRuleRefusalRows(rows, mounts))
			}
			failures := slices.Sorted(slices.Values(run.failures[pass]))
			for _, failure := range failures {
				t.Error(failure)
			}
			counts := run.counts[pass]
			judged := 0
			var lines []string
			for _, label := range slices.Sorted(maps.Keys(counts)) {
				judged += counts[label]
				lines = append(lines, fmt.Sprintf("%s: %d", label, counts[label]))
			}
			t.Logf("%d sends judged, %d failures; by kind:\n\t%s", judged, len(failures), strings.Join(lines, "\n\t"))
			if judged == 0 {
				t.Error("the pass judged no send")
			}
		})
	}
}

// callerRuleRefusalRows is the rows answered the code their mount's caller rule names
// (callerRule.Refusal), by mount, answer and kind of refusal, with how many callers each.
func callerRuleRefusalRows(rows []callerAnswer, mounts []callerMount) string {
	byName := map[string]callerMount{}
	for _, mount := range mounts {
		byName[mount.method+" "+mount.pattern] = mount
	}
	counted := map[string]int{}
	for _, row := range rows {
		mount, ok := byName[row.Method+" "+row.Pattern]
		if !ok || mount.rule().Refusal.IsZero() || row.Status != http.StatusForbidden || row.Code != mount.refusalName(mount.rule().Refusal) {
			continue
		}
		counted[fmt.Sprintf("%s %s %d %s, %s (%s)", row.Method, row.Pattern, row.Status, row.Code, row.Refusal, mount.rule().Kind)]++
	}
	var listed []string
	for _, name := range slices.Sorted(maps.Keys(counted)) {
		listed = append(listed, fmt.Sprintf("%s: %d callers", name, counted[name]))
	}
	return strings.Join(listed, "; ")
}

// callerLanesFor is how many lanes TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit deals its
// mounts to: one for each test go test runs at once (-parallel), and never more than there are
// mounts.
func callerLanesFor(mounts int) int {
	parallel, _ := flag.Lookup("test.parallel").Value.(flag.Getter).Get().(int)
	return max(1, min(mounts, parallel))
}

// callerEntries is each kind of caller as the table names it.
func callerEntries() []callerEntry {
	entries := make([]callerEntry, len(capturedCallers))
	for at, kind := range capturedCallers {
		entries[at] = callerEntry{ID: kind.id, What: kind.what}
	}
	return entries
}

// lane sends, for each server in turn, the mounts dealt to lane of lanes that the server is sent
// (callerServers): first the mounts that write nothing, on one world of the lane's, and then each
// mount that writes, on a world of its own, each mount a subtest by its name.
func (run *callerRun) lane(t *testing.T, mounts []callerMount, lane, lanes int) {
	for _, server := range callerServers {
		var shared, alone []callerMount
		for at := lane; at < len(mounts); at += lanes {
			switch mount := mounts[at]; {
			case mount.hook != server.hooks:
			case mount.writes():
				alone = append(alone, mount)
			default:
				shared = append(shared, mount)
			}
		}
		if len(shared)+len(alone) == 0 {
			continue
		}
		t.Run(server.String(), func(t *testing.T) {
			if len(shared) > 0 {
				t.Run("the mounts that write nothing", func(t *testing.T) {
					world := run.rig.world(t, server)
					for _, mount := range shared {
						t.Run(mount.name(), func(t *testing.T) { run.answers(t, world, server, mount) })
					}
				})
			}
			for _, mount := range alone {
				t.Run(mount.name(), func(t *testing.T) { run.answers(t, run.rig.world(t, server), server, mount) })
			}
		})
	}
}

// captureRouteIndexes writes the body GET /api/v1 and GET /api/v2 each answer a caller with no
// credential, on a server with the test hooks off and on, as the server wrote it (routeIndexes).
func (run *callerRun) captureRouteIndexes(t *testing.T) {
	t.Helper()
	indexes := run.rig.routeIndexes(t)
	for _, path := range slices.Sorted(maps.Keys(indexes)) {
		if err := os.WriteFile(path, indexes[path], 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
}

// routeIndexes is the body GET /api/v1 and GET /api/v2 each answer a caller with no credential,
// on a server of the sweep's world with the test hooks off and on, as the server wrote it, by the
// file of testdata it is captured in (callerRouteIndexPath).
func (rig *callerRig) routeIndexes(t *testing.T) map[string][]byte {
	t.Helper()
	indexes := map[string][]byte{}
	for _, server := range []callerServer{{hooks: false}, {hooks: true}} {
		world := rig.world(t, server)
		for _, version := range []apiVersion{apiV1, apiV2} {
			target := versionPrefix(version)
			response := world.serve(t, sweepSend{method: http.MethodGet, target: target}.request(t, "", ""))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s on a server with %s: status=%d body=%s", target, server, response.Code, cutBody(response.Body.String()))
			}
			suffix := ""
			if server.hooks {
				suffix = "_hooks"
			}
			indexes[fmt.Sprintf(callerRouteIndexPath, version, suffix)] = response.Body.Bytes()
		}
	}
	return indexes
}

// TestTheRouteIndexesAnswerAsAtTheBase holds GET /api/v1 and GET /api/v2, on a server with the test
// hooks off and on, to the bodies the base answered, byte for byte: the four captured beside the
// table of the base's answers (callerRouteIndexPath, routeIndexes). The indexes render a route's
// caller rule as the auth and the scopes the base rendered (callerRule.auth, callerRule.scopes), so
// nothing an index lists changes, but the description of a route whose answer a decided leak fix
// changed (indexDescriptionsDecided), which says what the route answers: every other field of that
// route, and every other route whole, is the base's.
func TestTheRouteIndexesAnswerAsAtTheBase(t *testing.T) {
	t.Parallel()
	indexes := newCallerRig(t).routeIndexes(t)
	for _, path := range slices.Sorted(maps.Keys(indexes)) {
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if bytes.Equal(indexes[path], want) {
			continue
		}
		for _, difference := range indexDifferences(want, indexes[path]) {
			t.Errorf("the index %s holds differs from what the server answers now: %s", path, difference)
		}
	}
}

// indexDescriptionsDecided are the routes whose description differs from the base's, each with the
// leak fix that changed what the route answers, which its description says.
var indexDescriptionsDecided = map[string]string{
	"DELETE /api/v1/delivery/session-groups/{id}":              sessionGroupDecision,
	"PATCH /api/v1/delivery/session-groups/{id}":               sessionGroupDecision,
	"DELETE /api/v2/session-groups/{id}":                       sessionGroupDecision,
	"PATCH /api/v2/session-groups/{id}":                        sessionGroupDecision,
	"POST /api/v1/deploys":                                     deployDecision,
	"POST /api/v2/deploys":                                     deployDecision,
	"GET /api/v1/github/app-installation/{owner}/{repo}":       appInstallationDecision,
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": appInstallationDecision,
}

// The leak fixes that changed what a route answers.
const (
	sessionGroupDecision    = "that refuses a write of a session group that holds a session its writer may not see"
	deployDecision          = "that answers a deploy of a repository no project its caller sees holds 404"
	appInstallationDecision = "that answers a repository its caller may not see as one the App is not installed on"
)

// indexDifferences names each difference between the captured index want and the answered index
// got, but for the descriptions of the routes indexDescriptionsDecided names: each route, by its
// method and path, whose entry differs, with both entries; a route one index lists and the other
// does not; a change of the order the routes are listed in; and a change of the index's other
// fields. It answers none where the two are the same but for those descriptions.
func indexDifferences(want, got []byte) []string {
	var base, head map[string]any
	if err := json.Unmarshal(want, &base); err != nil {
		return []string{fmt.Sprintf("the captured index does not decode: %v", err)}
	}
	if err := json.Unmarshal(got, &head); err != nil {
		return []string{fmt.Sprintf("the answered index does not decode: %v", err)}
	}
	// /api/v1's index lists its routes under routes, /api/v2's under items.
	list := "routes"
	if _, ok := base[list]; !ok {
		list = "items"
	}
	baseRoutes, _ := base[list].([]any)
	headRoutes, _ := head[list].([]any)
	if len(baseRoutes) == 0 {
		return []string{"the captured index lists no route under routes or items"}
	}
	delete(base, list)
	delete(head, list)
	var differences []string
	if !reflect.DeepEqual(base, head) {
		differences = append(differences, fmt.Sprintf("the index's fields beside its %s: captured %s, answered %s", list, compactJSON(base), compactJSON(head)))
	}
	named := func(routes []any) ([]string, map[string]map[string]any) {
		order := make([]string, 0, len(routes))
		byName := make(map[string]map[string]any, len(routes))
		for _, route := range routes {
			entry, _ := route.(map[string]any)
			name := fmt.Sprint(entry["method"], " ", entry["path"])
			order = append(order, name)
			byName[name] = entry
		}
		return order, byName
	}
	baseOrder, baseByName := named(baseRoutes)
	headOrder, headByName := named(headRoutes)
	for _, name := range baseOrder {
		was, now := baseByName[name], headByName[name]
		if now == nil {
			differences = append(differences, fmt.Sprintf("%s: captured %s, and the answered index lists no such route", name, compactJSON(was)))
			continue
		}
		compared := maps.Clone(was)
		if _, decided := indexDescriptionsDecided[name]; decided {
			compared["description"] = now["description"]
		}
		if !reflect.DeepEqual(compared, now) {
			differences = append(differences, fmt.Sprintf("%s: captured %s, answered %s", name, compactJSON(was), compactJSON(now)))
		}
	}
	for _, name := range headOrder {
		if baseByName[name] == nil {
			differences = append(differences, fmt.Sprintf("%s: answered %s, and the captured index lists no such route", name, compactJSON(headByName[name])))
		}
	}
	if len(differences) == 0 && !slices.Equal(baseOrder, headOrder) {
		differences = append(differences, fmt.Sprintf("the routes are listed in another order: captured %v, answered %v", baseOrder, headOrder))
	}
	return differences
}

// compactJSON is value encoded as JSON on one line, for a failure message.
func compactJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v (does not encode: %v)", value, err)
	}
	return string(encoded)
}

// requireTheBaseRows fails t unless rows hold the answers the base's own tests assert, on a server
// with the test hooks off: a capture that differs from one of them is wrong.
//
//   - PUT /api/v1/issues/{key}/steps/{id}: a person's sign-in is 403 STEP_WRITER, and the
//     project's daemon is answered 200 (TestAWriteThatNamesAnotherSessionIsRefused). That test's
//     daemon writes on the shared token, naming its session in the body, on a public project. The
//     sweep's project is private, where the shared token passes the daemon's check and then does
//     not find the issue (404 ISSUE_NOT_FOUND), so the row held to 200 here is the daemon's own
//     broker token, the route's control credential.
//   - GET /api/v1/inbox: the shared token is 403 OAUTH_SCOPE_REQUIRED, and GET
//     /api/v1/issues/{key} with no credential is 401 NO_IDENTITY (server_test.go).
//   - Every row that is not a GET, POST /api/v1/issues among them: a read-only token is 403
//     READ_ONLY_TOKEN (TestEveryRowAnswersEachReadOnlyTokenByItsClass).
//   - POST /api/v1/comments/{id}/reply: a sign-in cookie is 403 REPLY_FORBIDDEN
//     (comment_mentions_test.go). That test's other session is the shared token naming a session
//     that is not the delivery's in its body, which the handler's check of the attempt refuses 403
//     REPLY_FORBIDDEN. Here the body is the control's, which names the delivery's session, so
//     another session's broker token is refused before that check, 403 ACTOR_SESSION_MISMATCH
//     (TestABrokerTokenRefusesABodyActorNamingAnotherSession).
func requireTheBaseRows(t *testing.T, rows []callerAnswer) {
	t.Helper()
	byRow := map[callerRow]callerAnswer{}
	for _, row := range rows {
		byRow[row.row()] = row
	}
	require := func(method, pattern, caller string, status int, code string) {
		t.Helper()
		row, ok := byRow[callerRow{pattern, method, callerSetting(false), caller, callerSetting(false)}]
		switch {
		case !ok:
			t.Errorf("the table holds no row for %s %s as %s, which the base's own tests answer %d %s", method, pattern, caller, status, code)
		case row.Status != status || row.Code != code:
			t.Errorf("%s %s as %s: the table holds %s, and the base's own tests assert %d %s", method, pattern, caller, row.answered(), status, cmp.Or(code, "with no code"))
		}
	}
	const step = "/api/v1/issues/{key}/steps/{id}"
	require(http.MethodPut, step, "cookie", http.StatusForbidden, apicode.StepWriter.V1Name())
	require(http.MethodPut, step, "daemon", http.StatusOK, "")
	require(http.MethodGet, "/api/v1/inbox", "shared", http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
	require(http.MethodGet, "/api/v1/issues/{key}", "none", http.StatusUnauthorized, apicode.NoIdentity.V1Name())
	require(http.MethodPost, "/api/v1/issues", "read-only", http.StatusForbidden, apicode.ReadOnlyToken.V1Name())
	require(http.MethodPost, "/api/v1/comments/{id}/reply", "cookie", http.StatusForbidden, apicode.ReplyForbidden.V1Name())
	require(http.MethodPost, "/api/v1/comments/{id}/reply", "session-other", http.StatusForbidden, apicode.ActorSessionMismatch.V1Name())
	writes := 0
	for _, row := range rows {
		if row.Method == http.MethodGet || (row.Caller != "read-only" && row.Caller != "read-only-cut") {
			continue
		}
		writes++
		if row.Status != http.StatusForbidden || row.Code != contracts.DispatchReadOnlyToken {
			t.Errorf("%s %s as %s with test hooks %s: the table holds %s, and every row that is not a GET answers a read-only token 403 %s",
				row.Method, row.Pattern, row.Caller, row.Hooks, row.answered(), contracts.DispatchReadOnlyToken)
		}
	}
	if writes == 0 {
		t.Error("the table holds no row of a read-only token on a row that is not a GET")
	}
}

// callerTally is the run in a few lines: how many rows, by kind of caller and by kind of refusal,
// how long the run took, and how many worlds it made in how long.
func callerTally(rows []callerAnswer, lanes int, took time.Duration, rig *callerRig) string {
	byCaller, byRefusal := map[string]int{}, map[string]int{}
	for _, row := range rows {
		byCaller[row.Caller]++
		byRefusal[row.Refusal]++
	}
	var callers, refusals []string
	for _, kind := range capturedCallers {
		callers = append(callers, fmt.Sprintf("%s %d", kind.id, byCaller[kind.id]))
	}
	for _, kind := range []string{refusalEarly, refusalLate, refusalNone, refusalUnknown} {
		refusals = append(refusals, fmt.Sprintf("%s %d", kind, byRefusal[kind]))
	}
	return fmt.Sprintf("%d rows in %s over %d lanes, on %d worlds whose making took %s summed over the lanes; by caller: %s; by refusal: %s",
		len(rows), took.Round(time.Second), lanes, rig.worlds.Load(), time.Duration(rig.making.Load()).Round(time.Second),
		strings.Join(callers, ", "), strings.Join(refusals, ", "))
}
