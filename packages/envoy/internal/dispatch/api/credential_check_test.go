package api

// The state table of revocation on a socket: a socket resolves its credential again every
// CredentialCheck, one second, apart from the live socket's fifteen-second defaultStreamHeartbeat,
// and the check reads the process's identity cache and a broker token's kept answer, so a
// revocation committed on one process closes the sockets it opened on another at the first check
// after the other's entry ends. The table's rows run on two processes over one database, A and B,
// each a pool of its own, the revocation through A and the socket on B, with fake clocks for B's
// cache and its checks. The rest of the file holds the broker-token address-bucket check
// (TestTheSocketCheckSpendsNoAddressBucket), the 15-second heartbeat check beside the 1-second
// credential check (TestTheStreamHeartbeatStaysFifteenSecondsBesideAOneSecondCheck), and the live
// socket's own part, which writes no frame and takes no subscribe once its context ends.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkPerson is the person every cookie row of the state table signs in.
const checkPerson = "a.person@d.example"

// tokenRead is the text of the statement a personal token's lookup sends (lookUpPersonalToken),
// distinct from agentTokenUse's update, which a row counts by the token's SHA-256.
const tokenRead = "from agent_tokens"

// endedIssuer is the sign-in issuer of the state table's processes: it refuses every refresh, as
// an issuer that no longer grants the person does, so a confirmation that has lapsed ends the
// sign-in (identity.Membership). Every confirmation stands until a row lapses it, so only that
// row's request asks it anything.
type endedIssuer struct{}

func (endedIssuer) Refresh(context.Context, string) (oidc.Session, error) {
	return oidc.Session{}, oidc.ErrGrantRefused
}

// cacheClock is a process's identity-cache clock: the process's fake, with Now read through reads
// (verifierClock), which counts each read and can hold the reads made from a moment on. A check
// reads the cache's clock first whenever the cache holds an entry for its credential
// (identity.Cache.Session and Token), so a row reads the process between a check's start and its
// answer.
type cacheClock struct {
	*clocktest.Fake
	reads *verifierClock
}

func (c cacheClock) Now() time.Time { return c.reads.now() }

// checkProcess is one Dispatch server process of the state table, as cmd/dispatch builds one under
// a sign-in issuer: a pool of its own on the pair's database (storetest.TracedStore, a traced
// pool of its own on that database), whose statements counter sees; a cookie
// identity confirming membership with endedIssuer; and one identity cache on the process's fake
// clock that the identity, its membership and the API share, read through reads. Its sockets
// resolve their caller every check on that fake (Deps.CredentialCheck, Deps.Clock), and their
// pings and read deadlines run on fakes no one moves, so no ping goes out and no pong the runner
// holds back ends a socket: the checks a row moves through are the fake's alone.
type checkProcess struct {
	database  *store.Store
	counter   *statementCounter
	sessions  *peoplestore.PgSessionStore
	people    *peoplestore.PgPeopleStore
	cache     *identity.Cache
	clock     *clocktest.Fake
	reads     *verifierClock
	documents *docs.Service
	handler   http.Handler
	server    *httptest.Server
	sockets   *servedSockets
	// served is the server register mounted, whose socketCheckBound a row sets before the
	// process takes a socket.
	served *server
}

func newCheckProcess(t *testing.T, database *store.Store, check time.Duration) *checkProcess {
	t.Helper()
	return newCheckProcessOn(t, database, check, http.NewServeMux())
}

// checkMux is the mux a checkProcess mounts its server on: a ServeMux, or a routing.RecordingMux
// for a row that reads what register mounted.
type checkMux interface {
	RouteMux
	http.Handler
}

// newCheckProcessOn is newCheckProcess with the server mounted on mux.
func newCheckProcessOn(t *testing.T, database *store.Store, check time.Duration, mux checkMux) *checkProcess {
	t.Helper()
	counter := &statementCounter{}
	traced := storetest.TracedStore(t, database, counter)
	fake := clocktest.New(time.Now())
	reads := &verifierClock{fake: fake}
	cache := identity.NewCache(cacheClock{Fake: fake, reads: reads})
	sessions := peoplestore.NewPgSessionStore(traced.Pool)
	people := peoplestore.NewPgPeopleStore(traced.Pool, testSigningKey, nil)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache, Membership: &identity.Membership{
		People: people, Sessions: sessions, SignIn: endedIssuer{}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: cache,
	}}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: traced, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{
		Store: traced, Identity: person, IdentityCache: cache, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(mux.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return &checkProcess{
		database: traced, counter: counter, sessions: sessions, people: people, cache: cache, clock: fake, reads: reads,
		documents: documents, handler: mux, server: server, sockets: sockets, served: served,
	}
}

// serve answers one request on the process: method on target, with body as its JSON when it is not
// nil, carrying the headers of credential.
func (p *checkProcess) serve(t *testing.T, method, target string, body any, credential http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range credential {
		request.Header[name] = values
	}
	response := httptest.NewRecorder()
	p.handler.ServeHTTP(response, request)
	return response
}

// wsURL is the process's address for a socket at path.
func (p *checkProcess) wsURL(path string) string {
	return "ws" + strings.TrimPrefix(p.server.URL, "http") + path
}

// openLive opens GET /ws/live on the process with credential and reads it.
func (p *checkProcess) openLive(t *testing.T, credential http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, p.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), credential).read()
}

// openDocument opens the document socket of artifactID on the process with credential, as the
// dashboard's editor does, and closes it when the test ends.
func (p *checkProcess) openDocument(t *testing.T, artifactID string, credential http.Header) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{wsURL: p.wsURL("/ws/doc/" + artifactID), sockets: p.sockets, headers: credential, artifactID: artifactID, doc: crdt.New()}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	return peer
}

// signOut is the writes of a sign-out on the process (internal/dispatch/routes, authLogout, which
// this package cannot reach): checkPerson's sessions revoked and their sign-in forgotten, then the
// process's own entries for them dropped.
func (p *checkProcess) signOut(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := p.sessions.RevokeSessions(ctx, checkPerson); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	if err := p.people.End(ctx, checkPerson); err != nil {
		t.Fatalf("forget the sign-in: %v", err)
	}
	p.cache.ForgetLogin(checkPerson)
}

// checkPair is two processes on one database, A and B, and checkPerson signed in on it: a session
// generation, a refresh token and a membership confirmed now, written through the database's own
// stores, so neither process has read the cookie before a row presents it.
type checkPair struct {
	a, b     *checkProcess
	database *store.Store
	cookie   http.Header
}

func seedCheckCookie(t *testing.T, database *store.Store) http.Header {
	t.Helper()
	ctx := context.Background()
	if err := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil).SignIn(ctx, checkPerson, "refresh-token", ""); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(ctx, checkPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(checkPerson, generation, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}
}

func newCheckPair(t *testing.T, check time.Duration) *checkPair {
	t.Helper()
	database := storetest.Open(t)
	return newCheckPairOn(t, database, database, check)
}

// newCheckPairOn is newCheckPair on database, with B's pool on b, a store over database such as
// databaseClockAt's.
func newCheckPairOn(t *testing.T, database, b *store.Store, check time.Duration) *checkPair {
	t.Helper()
	return &checkPair{
		a: newCheckProcess(t, database, check), b: newCheckProcess(t, b, check), database: database,
		cookie: seedCheckCookie(t, database),
	}
}

// mint mints a personal token of checkPerson's on A through the route a person mints one on,
// with body naming its name, scopes and expiry, and answers its id and secret.
func (p *checkPair) mint(t *testing.T, body map[string]any) (id, secret string) {
	t.Helper()
	response := p.a.serve(t, http.MethodPost, "/api/v1/me/agent-tokens", body, p.cookie)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint a token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	minted := decodeBody[agentTokenResponse](t, response)
	return minted.ID, minted.Token
}

// createSpec gives checkPerson an issue whose spec she can open, created on A with her cookie, and
// answers the spec's document.
func (p *checkPair) createSpec(t *testing.T) string {
	t.Helper()
	if response := p.a.serve(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}, p.cookie); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := p.a.serve(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "A document", "spec": "The spec."}, p.cookie)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

// endSignInAsMembershipDoes ends checkPerson's sign-in on A as its membership check does: their
// confirmation is dated two hours back, past identity.MembershipMaxAge, A's clock moves past any
// entry it holds for them, and their next request on A refreshes the confirmation with the issuer,
// which refuses it, so A's Membership ends the sign-in (GroupRule.End: their sessions revoked, the
// refresh token forgotten) and drops A's entry. The request is refused.
func (p *checkPair) endSignInAsMembershipDoes(t *testing.T) {
	t.Helper()
	if _, err := p.database.Pool.Exec(context.Background(), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, checkPerson); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	p.a.clock.Advance(identity.IdentityCacheTTL)
	if response := p.a.serve(t, http.MethodGet, "/api/v1/whoami", nil, p.cookie); response.Code != http.StatusUnauthorized {
		t.Fatalf("the request on A that finds the confirmation lapsed: status=%d body=%s, want 401 once the issuer refused the refresh", response.Code, response.Body.String())
	}
}

// socketChecksResolve moves fake, the server's clock, through each check of the one socket open on
// served from first up to next, not including next, one at a time, and then waits for the check at
// next to be armed. At each check it waits for the socket to arm it, moves fake there, and waits
// until the check, and every project read started by then, has returned (checksReturn), and, where
// reads is not nil, until the check has read reads, the clock it reads first while the entry it
// resolves from stands: a check that skipped a beat, or one on a clock of its own, never makes the
// read. Each check has returned before the row moves on, so none reads a later moment than its
// own: a personal token's check reads the clock again once it has found its entry
// (identity.Cache.Reached), and that read made at next would be held there (socketClosesAtNext)
// and keep the check at next from starting.
//
// open says whether the socket is still open, nil where the row holds no socket, and the row fails
// as soon as it is not, naming the check not yet taken. The socket takes a check only once the one
// before has answered without closing it, so each check taken says the one before found the
// caller still resolving. Neither the arm of the check after nor a check's own count says it of
// that check, since a socket arms its next check before it asks the one due, and counts a check
// before a refusal closes it (whileCallerResolves): a row that needs a check's own answer passes
// next one check past the check after it.
func socketChecksResolve(t *testing.T, served *server, fake *clocktest.Fake, reads *verifierClock, first, next time.Time, check time.Duration, open func() bool, what string) {
	t.Helper()
	closed := func() bool { return open != nil && !open() }
	for at := first; ; at = at.Add(check) {
		armed := testwait.Until(t, what+": its check armed for "+at.Format(time.RFC3339Nano)+", or its end (the deadlines armed)", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, closed() || slices.ContainsFunc(armed, at.Equal)
		})
		if closed() {
			t.Fatalf("%s ended with its check at %s not yet taken (deadlines armed: %v), want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano), armed)
		}
		if !at.Before(next) {
			return
		}
		checked := served.heartbeatChecks.Load()
		var before int64
		if reads != nil {
			before = reads.reads.Load()
		}
		fake.Set(at)
		checksReturn(t, served, fmt.Sprintf("%s: its check at %s, and the project reads it started, to return, or its end", what, at.Format(time.RFC3339Nano)), checked, 1, closed)
		if served.heartbeatChecks.Load() == checked {
			t.Fatalf("%s ended with its check at %s not yet taken, want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano))
		}
		if reads != nil {
			waitUntil(t, fmt.Sprintf("%s: its check at %s to read its caller's entry, or its end", what, at.Format(time.RFC3339Nano)), func() bool {
				return closed() || reads.reads.Load() > before
			})
		}
	}
}

// socketClosesAtNext moves reads.fake to next, the first check at or past the end of the entry that
// held the socket's caller, holding that check's first read of reads until the row has seen the
// check after it armed, which the server arms as it takes next and takes only once the check before
// next has returned with the caller still resolving: the socket is open then, so no check before
// next closed it. It then lets the read go; the caller reads the close that check makes, and a
// product that waits on the server's clock before it closes a refused socket leaves it open there.
func socketClosesAtNext(t *testing.T, reads *verifierClock, next time.Time, check time.Duration, open func() bool, what string) {
	t.Helper()
	awaitArmedAt(t, reads.fake, "the check of "+what+" at its entry's end", next)
	release := reads.hold(t, next)
	reads.fake.Set(next)
	after := next.Add(check)
	armed := testwait.Until(t, "the check after the one at the end of "+what+"'s entry armed for "+after.Format(time.RFC3339Nano)+", or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := reads.fake.Armed()
		return armed, !open() || slices.ContainsFunc(armed, after.Equal)
	})
	if !open() {
		t.Fatalf("%s ended before the check at the end of its caller's entry (deadlines armed: %v): an earlier check closed it", what, armed)
	}
	release()
}

// brokerChecksWhileOpen moves fake through n checks of socket, one broker-token live socket, from
// first, waiting at each check that misses the verifier's kept answer for its fresh answer to
// reach the check (awaitSocketKeptEnd) before moving fake to the next check (which falls at the
// check's deadline, kept end plus CredentialCheck).
func brokerChecksWhileOpen(t *testing.T, fake *clocktest.Fake, rig *documentSocketTokenRig, socket *liveSocket, first, kept time.Time, n int, check time.Duration, open func() bool, what string) {
	t.Helper()
	at := first
	for range n + 1 {
		armed := testwait.Until(t, what+": its check armed for "+at.Format(time.RFC3339Nano)+", or its end (the deadlines armed)", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, !open() || slices.ContainsFunc(armed, at.Equal)
		})
		if !open() {
			t.Fatalf("%s ended with its check at %s not yet taken (deadlines armed: %v), want it open: an earlier check refused its caller", what, at.Format(time.RFC3339Nano), armed)
		}
		if at.Equal(first.Add(time.Duration(n) * check)) {
			return
		}
		beforeReads := rig.verifierClock.reads.Load()
		fake.Set(at)
		if at.Before(kept) {
			waitUntil(t, fmt.Sprintf("%s: the check at %s to read its caller's entry", what, at.Format(time.RFC3339Nano)), func() bool {
				return !open() || rig.verifierClock.reads.Load() > beforeReads
			})
		} else {
			kept = at.Add(ciphertoken.AffirmativeCacheTTL)
			awaitSocketKeptEnd(t, socket, kept, fmt.Sprintf("%s: the check at %s to take its fresh kept answer", what, at.Format(time.RFC3339Nano)))
		}
		at = at.Add(check)
	}
}

// registeredLiveSocket is rig's one live socket, once the server has registered it.
func registeredLiveSocket(t *testing.T, rig *documentSocketTokenRig) *liveSocket {
	t.Helper()
	var socket *liveSocket
	waitUntil(t, "the live socket to register", func() bool {
		all := rig.served.liveSockets.all()
		if len(all) == 1 {
			socket = all[0]
			return true
		}
		return false
	})
	return socket
}

// awaitSocketKeptEnd waits until the kept end socket's broker-token checks share
// (brokerSocketKept) is until, or socket has ended. callerStillResolves sets that end only once
// the broker's live answer has reached the check, so a row that waits on it moves its clock to
// the check's deadline only once the check can no longer take that deadline for its answer. A
// read of the verifier's clock tells the row less: answerCache.remember's read comes before the
// answer reaches the check.
func awaitSocketKeptEnd(t *testing.T, socket *liveSocket, until time.Time, what string) {
	t.Helper()
	kept, ok := socket.ctx.Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	if !ok {
		t.Fatalf("%s: the socket's context carries no brokerSocketKept", what)
	}
	waitUntil(t, what, func() bool { return ended(socket.ctx.Done()) || kept.get().Equal(until) })
}

// keptAnswers is the bound on how many times n checks of one credential, from the open, read it
// again, each read starting an entry or a kept answer that stands entry. A check's reads land on
// its own moment where the row waits for it to return (socketChecksResolve), and on its own or the
// next one's where the row moves on once it has read the verifier's clock (brokerChecksWhileOpen),
// so the read that finds an entry ended comes at its end or one check after, and the entry it
// keeps starts there or one check later still: entries stand entry to entry and two checks. The
// upgrade's entry starts at the open, so the first read again is at its end or one check after.
// Most is the count where every entry stands entry, least where every one stands two checks more.
// A check that read the credential each time, or an entry that stood longer, falls outside.
func keptAnswers(n int, entry, check time.Duration) (least, most int) {
	checks := int(entry / check)
	return (n-checks)/(checks+2) + 1, (n + 1) / checks
}

// requireKept fails when got, what n checks of one credential did, is outside keptAnswers' bound
// for entries that stand entry: once at each entry's end, or one check after it.
func requireKept(t *testing.T, what string, got, n int, entry, check time.Duration) {
	t.Helper()
	least, most := keptAnswers(n, entry, check)
	if got < least || got > most {
		t.Fatalf("%s %d times, want %d to %d: once at the end of each %s entry", what, got, least, most, entry)
	}
	t.Logf("%s %d times, once at the end of each %s entry (%d to %d)", what, got, entry, least, most)
}

// ended reports whether done has closed.
func ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// A check that cannot answer within its bound closes its socket for a reopen: on B, a personal
// token of checkPerson's opens a live socket, and A revokes the token, which B's identity cache
// does not hear of. Both token tables are then held under an ACCESS EXCLUSIVE lock, and B's clock
// moves, a check at a time, to the first check at or past the end of B's entry for the token: that
// check misses the entry, and its lookup waits on the lock past the bound B holds a check to
// (socketCheckBound, short here). The socket closes with 4001, on which the page opens it again,
// while the lock still holds the lookup; the reopened upgrade would read the revocation.
//
// Control: a check with no bound (whileCallerResolves calling stillResolves itself) waits on the
// lookup until the identity read's own bound (identityReadTimeout, ten seconds) ends it, and the
// socket then closes with 1008, as for a refused caller: the row fails at the close code.
func TestASocketCheckPastItsBoundClosesTheSocketForAReopen(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	pair.b.served.socketCheckBound = 200 * time.Millisecond
	id, secret := pair.mint(t, map[string]any{"name": "a token checked past the bound", "scopes": []string{model.ScopePerson}})
	opened := pair.b.clock.Now()
	client := pair.b.openLive(t, http.Header{"Authorization": {"Bearer " + secret}})
	if response := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	lock, err := pair.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(context.Background(), `lock table agent_tokens, agent_read_tokens in access exclusive mode`); err != nil {
		t.Fatalf("lock the token tables: %v", err)
	}
	next := opened.Add(check)
	for next.Before(opened.Add(identity.IdentityCacheTTL)) {
		next = checkedThrough(t, pair.b.served, pair.b.clock, next, 1, check, 1)
	}
	awaitArmedAt(t, pair.b.clock, "B's check at the end of its entry for the token", next)
	pair.b.clock.Set(next)
	if code, _ := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose {
		t.Fatalf("the live socket whose check waited on a held lookup past its bound closed with %d, want %d, on which the page reopens it", code, contracts.LiveSocketMaxAgeClose)
	}
}

// A live socket whose upgrade's read of its caller outlasts a check and that check's bound still
// opens: no check of the socket runs before its upgrade has resolved its caller
// (whileCallerResolves), so none joins the read the upgrade waits on and cancels it there. On B,
// checkPerson's cookie opens a live socket while the table its sign-in's read reads,
// user_sessions, is held under an ACCESS EXCLUSIVE lock. Once that read waits on the lock and the
// socket's checks wait for the upgrade's resolution (server.liveChecksAwaitingUpgrade), B's clock
// moves to the check CredentialCheck after the request came, and ten of B's bounds on a check
// (socketCheckBound, short here) pass on the real clock with the upgrade unanswered. The lock then
// goes, the upgrade is answered 101, the socket's first check is armed CredentialCheck after its
// resolution, and the socket stays open through it: the check after it is taken
// (socketChecksResolve).
//
// Controls: the live socket mounted without awaitLiveUpgrade arms its first check at the request's
// arrival, which the row waits for in place of the wait for the resolution; that check joins the
// held read, passes its bound and cancels the upgrade, which then answers while the lock still
// holds its read, and the row fails there. A check that refuses every caller but a broker token
// (callerStillResolves) leaves the upgrade its 101 and closes the socket at its first check, and
// the row fails at the check after, not yet taken.
func TestALiveSocketWhoseUpgradeReadOutlastsACheckStillOpens(t *testing.T) {
	t.Parallel()
	const check = time.Second
	const bound = 100 * time.Millisecond
	pair := newCheckPair(t, check)
	pair.b.served.socketCheckBound = bound
	arrived := pair.b.clock.Now()
	lock, err := pair.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(context.Background(), `lock table user_sessions in access exclusive mode`); err != nil {
		t.Fatalf("lock the sessions: %v", err)
	}
	awaiting := pair.b.served.liveChecksAwaitingUpgrade.Load()
	upgrade := dialHeld(t, pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), pair.cookie)
	waitUntil(t, "the upgrade's read of the sign-in to wait on the lock", func() bool { return lockWaiters(t, pair.database) > 0 })
	first := arrived.Add(check)
	waitUntil(t, "the socket's checks to wait for the upgrade's resolution, or its first check armed for "+first.Format(time.RFC3339Nano), func() bool {
		return pair.b.served.liveChecksAwaitingUpgrade.Load() > awaiting || slices.ContainsFunc(pair.b.clock.Armed(), first.Equal)
	})
	pair.b.clock.Set(first)
	select {
	case <-upgrade.answered:
		t.Fatalf("the upgrade answered %s (%v) while its read of the sign-in still waited on the lock: a check cancelled the upgrade it was there to keep", upgrade.answer(), upgrade.err)
	case <-time.After(10 * bound):
	}
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	testwait.Receive(t, "the upgrade's answer once its read of the sign-in went on", upgrade.answered)
	if upgrade.err != nil {
		t.Fatalf("the live socket whose upgrade's read outlasted a check and its bound was answered %s (%v), want 101", upgrade.answer(), upgrade.err)
	}
	client := newSocketClient(upgrade.conn).read()
	socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, first.Add(check), first.Add(3*check), check, client.open, "the live socket whose upgrade's read outlasted a check")
}

// The state table of revocation on a socket: a revocation committed on A closes the socket B holds
// for the credential at the first check after B's entry for it ends, at most the entry's 5
// seconds and one check on B's clock, and a request on B is refused after it; while the credential
// stands, B's checks read its entry and no statement; and a check of 15 seconds leaves the socket
// open 10 seconds after the revocation. B's checks and its cache run on one fake the row moves a
// check at a time: each check short of the entry's end finds the entry (socketChecksResolve), and
// the close is the check's at that end (socketClosesAtNext). A read-only token opens no live
// socket (403 READ_ONLY_TOKEN, refuseLimitedToken), so its row is its requests on B.
func TestARevokedCredentialClosesItsSocketAtTheNextCheckAfterItsEntryEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second

	// liveRow is a row whose credential opens a live socket on pair's B and is revoked through A.
	liveRow := func(t *testing.T, pair *checkPair, credential func(*checkPair) http.Header, revoke func(*testing.T, *checkPair), entry time.Duration, refusedCode string) {
		t.Helper()
		presented := credential(pair)
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, presented)
		revoke(t, pair)
		// The revocation committed with B's clock standing at the open: the row's bound is read
		// from that moment.
		next := opened.Add(entry)
		socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, client.open, "the live socket")
		socketClosesAtNext(t, pair.b.reads, next, check, client.open, "the live socket")
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at the first check after its caller's entry ended, want 1008", closed.Code, closed.Text)
		}
		response := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, presented)
		if response.Code != http.StatusUnauthorized || (refusedCode != "" && responseCode(t, response) != refusedCode) {
			t.Fatalf("a request on B after the close: status=%d body=%s, want 401 %s", response.Code, response.Body.String(), refusedCode)
		}
	}
	// documentRow is a row whose cookie opens a document socket on B and whose sign-in A ends.
	documentRow := func(t *testing.T, end func(*testing.T, *checkPair)) {
		t.Helper()
		pair := newCheckPair(t, check)
		artifactID := pair.createSpec(t)
		opened := pair.b.clock.Now()
		peer := pair.b.openDocument(t, artifactID, pair.cookie)
		end(t, pair)
		next := opened.Add(identity.IdentityCacheTTL)
		open := func() bool { return !ended(peer.connection().Ended) }
		socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, open, "the document socket")
		socketClosesAtNext(t, pair.b.reads, next, check, open, "the document socket")
		testwait.Receive(t, "the document socket's close at the first check after its cookie's entry ended", peer.connection().Ended)
		// The room goes on without the peer: an edit after the close lands in the room.
		if _, err := replaceDocumentText(pair.b.database, pair.b.documents, artifactID, "written after the close", model.Actor{Kind: "user", ID: "another@d.example"}); err != nil {
			t.Fatalf("edit the document after the close: %v", err)
		}
		text, _, err := pair.b.documents.TextWithToken(context.Background(), artifactID)
		if err != nil || !strings.Contains(text, "written after the close") {
			t.Fatalf("read the document after the close: text=%q err=%v, want the edit in the room", text, err)
		}
		if response := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, pair.cookie); response.Code != http.StatusUnauthorized {
			t.Fatalf("a request on B after the close: status=%d body=%s, want 401", response.Code, response.Body.String())
		}
	}
	cookie := func(pair *checkPair) http.Header { return pair.cookie }
	signOut := func(t *testing.T, pair *checkPair) { pair.a.signOut(t) }
	membershipEnds := func(t *testing.T, pair *checkPair) { pair.endSignInAsMembershipDoes(t) }
	revokeToken := func(id *string) func(*testing.T, *checkPair) {
		return func(t *testing.T, pair *checkPair) {
			if response := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+*id, nil, pair.cookie); response.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
			}
		}
	}

	t.Run("1 a sign-out closes the cookie's live socket", func(t *testing.T) {
		t.Parallel()
		liveRow(t, newCheckPair(t, check), cookie, signOut, identity.IdentityCacheTTL, "")
	})
	t.Run("2 a sign-out closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, signOut)
	})
	t.Run("3 a sign-in Membership ends closes the cookie's live socket", func(t *testing.T) {
		t.Parallel()
		liveRow(t, newCheckPair(t, check), cookie, membershipEnds, identity.IdentityCacheTTL, "")
	})
	t.Run("4 a sign-in Membership ends closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, membershipEnds)
	})
	t.Run("5 a revoke closes a writing personal token's live socket", func(t *testing.T) {
		t.Parallel()
		var id string
		liveRow(t, newCheckPair(t, check), func(pair *checkPair) http.Header {
			var secret string
			id, secret = pair.mint(t, map[string]any{"name": "the socket's token", "scopes": []string{model.ScopePerson}})
			return withBearer(secret)
		}, revokeToken(&id), identity.IdentityCacheTTL, "TOKEN_REVOKED")
	})
	t.Run("6 a revoke refuses a read-only personal token on B at the first request after its entry", func(t *testing.T) {
		t.Parallel()
		pair := newCheckPair(t, check)
		id, secret := pair.mint(t, map[string]any{"name": "the read-only token", "scopes": []string{model.ScopeRead, model.ScopePerson}})
		presented := withBearer(secret)
		conn, response, err := dialLive(t, gws.DefaultDialer, pair.b.wsURL("/ws/live"), presented)
		if err == nil {
			_ = conn.Close()
			t.Fatal("a read-only token opened a live socket on B, want it refused 403 READ_ONLY_TOKEN before the upgrade")
		}
		if response == nil {
			t.Fatalf("a read-only token's upgrade on B: %v (no response), want 403 READ_ONLY_TOKEN", err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden || responseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBuffer(body)}) != "READ_ONLY_TOKEN" {
			t.Fatalf("a read-only token's upgrade on B: status=%d body=%s (%v), want 403 READ_ONLY_TOKEN", response.StatusCode, body, err)
		}
		opened := pair.b.clock.Now()
		if read := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, presented); read.Code != http.StatusOK {
			t.Fatalf("a read on B with the read-only token: status=%d body=%s, want 200", read.Code, read.Body.String())
		}
		revokeToken(&id)(t, pair)
		pair.b.clock.Set(opened.Add(identity.IdentityCacheTTL - time.Millisecond))
		if read := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, presented); read.Code != http.StatusOK {
			t.Fatalf("a read on B inside its entry after the revoke on A: status=%d body=%s, want 200 from the entry", read.Code, read.Body.String())
		}
		pair.b.clock.Set(opened.Add(identity.IdentityCacheTTL))
		if read := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, presented); read.Code != http.StatusUnauthorized || responseCode(t, read) != "TOKEN_REVOKED" {
			t.Fatalf("a read on B once its entry ended: status=%d body=%s, want 401 TOKEN_REVOKED", read.Code, read.Body.String())
		}
	})
	t.Run("7 a personal token's expiry closes its live socket at the first check after it", func(t *testing.T) {
		t.Parallel()
		// B's database clock stands at one moment (databaseClockAt), and the token expires four
		// seconds after it, so B's upgrade reads four seconds left however long the mint and the
		// open took: B's entry for the token is cut to them, less than its five seconds, and the
		// first check at or past them is the fourth. The expiry then moves to the moment B's clock
		// stands at, as that clock passing it would read, so that check misses the entry and its
		// lookup reads the token expired, which is what a refusal of it reads.
		const life = 4 * time.Second
		database := storetest.Open(t)
		at := databaseNow(t, database.Pool).Add(time.Minute)
		pair := newCheckPairOn(t, database, databaseClockAt(t, database, at), check)
		var id string
		liveRow(t, pair, func(pair *checkPair) http.Header {
			var secret string
			id, secret = pair.mint(t, map[string]any{"name": "the expiring token", "scopes": []string{model.ScopePerson}, "expires_at": at.Add(life).Format(time.RFC3339Nano)})
			return withBearer(secret)
		}, func(t *testing.T, pair *checkPair) {
			setTokenExpiry(t, pair.database, tokenKinds[0], id, at)
		}, life, "TOKEN_EXPIRED")
	})
	t.Run("8 a broker token the broker stops holding live closes its live socket", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newDocumentSocketTokenRig(t, check, fake)
		caller := newBrokerCaller(t)
		const token = "a-token-the-broker-stops-holding-live"
		rig.broker.Says(token, liveNamedToken(caller.jkt))
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
		rig.broker.Says(token, ciphertoken.Introspection{Active: false})
		// The verifier keeps the upgrade's answer AffirmativeCacheTTL from the upgrade, the token's
		// own expiry being an hour on (liveNamedToken).
		hold := ciphertoken.AffirmativeCacheTTL
		next := opened.Add(hold)
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), next, check, client.open, "the broker token's live socket")
		socketClosesAtNext(t, rig.verifierClock, next, check, client.open, "the broker token's live socket")
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the broker token's live socket closed with %d %q, want 1008", closed.Code, closed.Text)
		}
		response := httptest.NewRecorder()
		rig.api.ServeHTTP(response, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if response.Code != http.StatusUnauthorized || responseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("a request after the close: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, response.Body.String())
		}
	})
	t.Run("9 a cookie's live socket stays open across 20 checks reading its entry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		personCookie := seedCheckCookie(t, database)
		process := newCheckProcess(t, database, check)
		opened := process.clock.Now()
		client := process.openLive(t, personCookie)
		since := process.counter.mark()
		socketChecksResolve(t, process.served, process.clock, process.reads, opened.Add(check), opened.Add(22*check), check, client.open, "the cookie's live socket")
		// The 21st check's being taken says the first 20 found the session resolving; each entry
		// stands five checks from the read that kept it, so 20 checks read the session once at each
		// entry's end (keptAnswers) and at no other.
		requireKept(t, "20 checks of the cookie's live socket read its session", process.counter.count(since, actorReadText, checkPerson), 20, identity.IdentityCacheTTL, check)
		client.sentNothingUnread(t, "the cookie's live socket across its checks")
	})
	t.Run("9a a personal token's live socket stays open across 20 checks reading its entry", func(t *testing.T) {
		t.Parallel()
		pair := newCheckPair(t, check)
		_, secret := pair.mint(t, map[string]any{"name": "the socket's token", "scopes": []string{model.ScopePerson}})
		hash := sha256.Sum256([]byte(secret))
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, withBearer(secret))
		since := pair.b.counter.mark()
		socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), opened.Add(22*check), check, client.open, "the personal token's live socket")
		requireKept(t, "20 checks of the personal token's live socket looked the token up", pair.b.counter.count(since, tokenRead, fmt.Sprint(hash[:])), 20, identity.IdentityCacheTTL, check)
		client.sentNothingUnread(t, "the personal token's live socket across its checks")
	})
	t.Run("9b a broker token's live socket stays open across 20 checks reading its kept answer", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newDocumentSocketTokenRig(t, check, fake)
		caller := newBrokerCaller(t)
		const token = "a-token-the-broker-holds-live"
		rig.broker.Says(token, liveNamedToken(caller.jkt))
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
		socket := registeredLiveSocket(t, rig)
		asked := rig.broker.Count()
		brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(ciphertoken.AffirmativeCacheTTL), 21, check, client.open, "the broker token's live socket")
		requireKept(t, "20 checks of the broker token's live socket asked the broker", int(rig.broker.Count()-asked), 20, ciphertoken.AffirmativeCacheTTL, check)
		client.sentNothingUnread(t, "the broker token's live socket across its checks")
	})
	t.Run("10 a sign-out leaves the cookie's live socket open 10 seconds under a 15-second check", func(t *testing.T) {
		t.Parallel()
		const long = 15 * time.Second
		pair := newCheckPair(t, long)
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, pair.cookie)
		pair.a.signOut(t)
		awaitArmedAt(t, pair.b.clock, "the socket's first check", opened.Add(long))
		pair.b.clock.Set(opened.Add(10 * time.Second))
		client.sentNothingUnread(t, "the cookie's live socket 10 seconds after the sign-out under a 15-second check")
		pair.b.clock.Set(opened.Add(long))
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at its 15-second check, want 1008", closed.Code, closed.Text)
		}
	})
}

// strangerAtTheSocketsAddress answers a function that sends GET /api/v1/whoami to rig's server
// with a broker token of the caller's own naming, from 127.0.0.1, the address the rig's sockets
// connect from and the verifier keys their bucket on (auth.ForwardedAddress drops the port).
func strangerAtTheSocketsAddress(t *testing.T, rig *documentSocketTokenRig) func(token string) *httptest.ResponseRecorder {
	t.Helper()
	stranger := newBrokerCaller(t)
	return func(token string) *httptest.ResponseRecorder {
		request := stranger.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
		request.RemoteAddr = "127.0.0.1:40001"
		response := httptest.NewRecorder()
		rig.api.ServeHTTP(response, request)
		return response
	}
}

// A check asks a broker token's kept answer through ciphertoken.Verifier.LiveUntil, which spends
// nothing of the source address's bucket (unlike Verify, which spends one introspection per call):
// a stranger who empties an address's bucket must not close every socket opened from it. A live
// answer gives back what it took, so only an empty bucket tells the two apart: the stranger empties
// it after the upgrade, with one token the broker never issued (asked about, and
// not given back) and a second it is refused 429 for. 100 checks after that, across 20 of the
// verifier's kept answers, each refreshed at the broker, leave the socket open and the bucket where
// the stranger left it, refusing the stranger's third token 429 too. The verifier's clock is the
// checks' fake, and the bucket refills one introspection an hour on it, so no refill falls inside
// the row.
func TestTheSocketCheckSpendsNoAddressBucket(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(options *ciphertoken.Options) {
		options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
	}))
	caller := newBrokerCaller(t)
	const token = "a-token-whose-socket-outlives-an-empty-bucket"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()

	stranger := strangerAtTheSocketsAddress(t, rig)
	if response := stranger("a-stranger's-token-1"); response.Code != http.StatusUnauthorized || responseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the stranger's first token: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE, asked of the broker", response.Code, response.Body.String())
	}
	if response := stranger("a-stranger's-token-2"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's second token: status=%d body=%s, want 429: the bucket is empty", response.Code, response.Body.String())
	}
	socket := registeredLiveSocket(t, rig)
	asked := rig.broker.Count()
	brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(ciphertoken.AffirmativeCacheTTL), 101, check, client.open, "the broker token's live socket beside an empty bucket")
	requireKept(t, "100 checks asked the broker", int(rig.broker.Count()-asked), 100, ciphertoken.AffirmativeCacheTTL, check)
	if response := stranger("a-stranger's-token-3"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's third token after 100 checks: status=%d body=%s, want 429: the checks took nothing from the bucket and gave nothing back", response.Code, response.Body.String())
	}
}

// socketCheckWaitsOnAFlight reports whether a goroutine of the process waits in a select under a
// live socket's broker-token check (callerStillResolves, through
// ciphertoken.Verifier.LiveKeptUntil). The one select on that path is the verifier's wait on the
// flight the check opened or joined. No state the row can read shows that wait: the check's last
// act the row sees before it is its read of the verifier's clock, which comes before the check's
// look at the cache and its join.
func socketCheckWaitsOnAFlight() bool {
	return goroutinesParkedIn("select", "ciphertoken.(*Verifier).LiveKeptUntil(", "api.(*server).callerStillResolves(") > 0
}

// A live socket's check that joins the flight of a request the address bucket refuses takes the
// broker's answer, not the refusal: an emptied bucket closes no sound socket. A stranger empties
// the bucket of the address the socket connects from, as in
// TestTheSocketCheckSpendsNoAddressBucket. The verifier reads a clock of its own, as the row of
// the slow broker in another request's flight does
// (TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds), so the kept answer ends on
// it while the server's clock stands short of the socket's check at that end. A request on the
// socket's token from that address then misses the cache and opens the token's flight, inside
// which the address the verifier reads (Options.Address) holds it before the bucket is read; the
// server's clock moves to the check, which misses the cache and joins that flight; and the request
// is let go once the check waits on the flight. The bucket refuses the request 429, and the check
// asks the broker again, spending nothing, so the socket stays open with the broker's fresh kept
// answer.
//
//nolint:paralleltest // the row reads every goroutine of the process (socketCheckWaitsOnAFlight), and another test's socket check waiting on a flight would read as this one's.
func TestASocketCheckJoinedToARateLimitedRequestGetsTheBrokersAnswer(t *testing.T) {
	const check = time.Second
	fake := clocktest.New(time.Now())
	cacheClock := &verifierClock{fake: clocktest.New(fake.Now())}
	opened := fake.Now()
	var holdNext atomic.Bool
	atAddress, letGo := make(chan struct{}, 1), make(chan struct{})
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.Now = cacheClock.now
		address := o.Address
		o.Address = func(r *http.Request) string {
			if holdNext.CompareAndSwap(true, false) {
				atAddress <- struct{}{}
				<-letGo
			}
			return address(r)
		}
	}))
	release := sync.OnceFunc(func() { close(letGo) })
	testcleanup.Add(t, release)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-check-joins-a-refused-request"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
	socket := registeredLiveSocket(t, rig)
	stranger := strangerAtTheSocketsAddress(t, rig)
	if response := stranger("a-stranger's-token-1"); response.Code != http.StatusUnauthorized || responseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the stranger's first token: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE, asked of the broker", response.Code, response.Body.String())
	}
	if response := stranger("a-stranger's-token-2"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's second token: status=%d body=%s, want 429: the bucket is empty", response.Code, response.Body.String())
	}

	keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
	for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
		awaitArmedAt(t, fake, "the socket's check that reads the kept answer", at)
		before := cacheClock.reads.Load()
		cacheClock.fake.Set(at)
		fake.Set(at)
		waitUntil(t, "the socket's check to read the verifier's clock", func() bool {
			return cacheClock.reads.Load() > before
		})
	}
	asked := rig.broker.Count()

	// The kept answer ends on the verifier's clock alone, so the request, not the socket's
	// check, opens the token's flight, and is held in it before the bucket is read.
	cacheClock.fake.Set(keptEnd)
	holdNext.Store(true)
	request := caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
	request.RemoteAddr = "127.0.0.1:40001"
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.api.ServeHTTP(response, request)
		answered <- response
	}()
	testwait.Receive(t, "the request to open the token's flight and reach the address bucket", atAddress)

	awaitArmedAt(t, fake, "the socket's check at the kept answer's end", keptEnd)
	fake.Set(keptEnd)
	waitUntil(t, "the socket's check at the kept answer's end to wait on the request's flight", socketCheckWaitsOnAFlight)
	release()

	if response := testwait.Receive(t, "the request to be answered once let go", answered); response.Code != http.StatusTooManyRequests || responseCode(t, response) != "BROKER_TOKEN_RATE_LIMITED" {
		t.Fatalf("the request from the emptied address: status=%d body=%s, want 429 BROKER_TOKEN_RATE_LIMITED", response.Code, response.Body.String())
	}
	awaitSocketKeptEnd(t, socket, keptEnd.Add(ciphertoken.AffirmativeCacheTTL), "the socket's check to take the broker's answer once the flight it joined was refused at the bucket")
	if ended(socket.ctx.Done()) {
		code, _ := client.closeCode(t)
		t.Fatalf("the socket closed with %d once the request's flight its check joined was refused at the bucket, want it open with the broker's answer", code)
	}
	if got := rig.broker.Count() - asked; got != 1 {
		t.Fatalf("the refused request and the socket's check brought the broker %d introspections, want 1: the check's own", got)
	}
}

// The live socket's ping and heartbeat frame keep defaultStreamHeartbeat's fifteen seconds beside
// the check's one second: a server built with no CredentialCheck set checks its sockets every
// second and pings them every fifteen. The checks run on the server's clock and the pings on a
// fake of their own; fifteen checks move the server's clock fifteen seconds with the socket's first
// ping still armed at fifteen seconds on its own clock and no non-heartbeat frame sent
// (sentNothingUnread skips heartbeats), and the ping clock's move there sends the heartbeat frame.
func TestTheStreamHeartbeatStaysFifteenSecondsBesideAOneSecondCheck(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	checks, pings := clocktest.New(start), clocktest.New(start)
	rig := newLiveSocketRig(t, testServerOptions{clock: checks, liveSocketClock: clocktest.Held(), liveSocketPingClock: pings}, nil)
	check := rig.served.deps.CredentialCheck
	client := rig.dialBuild(t, "dev", asUser("alice"))
	firstPing := start.Add(defaultStreamHeartbeat)
	pings.AwaitArmedAt(t, "the socket's first ping", firstPing)
	socketChecksResolve(t, rig.served, checks, nil, start.Add(check), start.Add(16*check), check, client.open, "the socket")
	client.sentNothingUnread(t, "the socket across fifteen checks inside its first heartbeat")
	if armed := pings.Armed(); !slices.ContainsFunc(armed, firstPing.Equal) {
		t.Fatalf("after fifteen checks the ping clock holds %v, want the first ping still armed at %s", armed, firstPing)
	}
	pings.Set(firstPing)
	if data := client.take(t, "the heartbeat at fifteen seconds"); string(data) != `{"type":"heartbeat"}` {
		t.Fatalf("the socket's first frame = %s, want its heartbeat", data)
	}
}

// pickState is where a pickHold holds a live socket's writer: at a look that found nothing
// waiting, or at one that found a hub frame waiting and the stream empty, which is the look after
// the pick took a stream frame ahead of a hub frame (liveSocket.write's taken).
type pickState int

const (
	pickIdle pickState = iota
	pickTaken
)

// pickHold holds a live socket's writer at its beforePick, between its look at the hub's queue and
// its pick, in a state pickState names. holdNext arms one hold, waitHeld waits until the writer is
// held and answers where, and release lets it pick.
type pickHold struct {
	armed  atomic.Bool
	held   chan pickState
	resume chan struct{}
	// done ends every hold when the test ends, ahead of the rig's cleanups, which wait for the
	// socket's writer.
	done chan struct{}
}

func newPickHold(t *testing.T) *pickHold {
	hold := &pickHold{held: make(chan pickState), resume: make(chan struct{}), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(hold.done) })
	return hold
}

// beforePick is the socket's.
func (h *pickHold) beforePick(socket *liveSocket, takesStream bool) {
	var state pickState
	switch {
	case takesStream && len(socket.stream) == 0 && len(socket.queue) == 0:
		state = pickIdle
	case !takesStream && len(socket.stream) == 0 && len(socket.queue) > 0:
		state = pickTaken
	default:
		return
	}
	if !h.armed.CompareAndSwap(true, false) {
		return
	}
	select {
	case h.held <- state:
	case <-h.done:
		return
	}
	select {
	case <-h.resume:
	case <-h.done:
	}
}

func (h *pickHold) holdNext() { h.armed.Store(true) }

// waitHeld waits until the writer is held and answers where. Its one bound is the test binary's
// deadline (testwait.Receive).
func (h *pickHold) waitHeld(t *testing.T) pickState {
	t.Helper()
	return testwait.Receive(t, "the writer held at its pick", h.held)
}

func (h *pickHold) release() { h.resume <- struct{}{} }

// refusedSocketRig is a live socket rig whose person a row ends (endableIdentity), with its checks
// on fake, the server's clock, its pings on pings and its read deadlines on a fake no one moves,
// and its writer's picks held by writer.
type refusedSocketRig struct {
	*liveSocketRig
	person *endableIdentity
	fake   *clocktest.Fake
	pings  *clocktest.Fake
	writer *pickHold
	events *fakeLiveKind
}

func newRefusedSocketRig(t *testing.T, listen func(net.Listener) net.Listener) *refusedSocketRig {
	t.Helper()
	rig := &refusedSocketRig{
		person: &endableIdentity{}, fake: clocktest.New(time.Now()), pings: clocktest.New(time.Now()),
		writer: newPickHold(t), events: newFakeLiveKind(1, 0),
	}
	rig.liveSocketRig = newLiveSocketRig(t, testServerOptions{
		identity: rig.person, clock: rig.fake, liveSocketClock: clocktest.Held(), liveSocketPingClock: rig.pings,
		liveKinds: map[string]liveKind{liveEventsView: rig.events.kind(true)},
	}, listen)
	rig.served.liveWriterBeforePick = rig.writer.beforePick
	return rig
}

// openHeld opens a socket with its writer held at its first, idle, pick, and answers the page, the
// socket, and the count of the pings the page has read.
func (rig *refusedSocketRig) openHeld(t *testing.T) (*socketClient, *liveSocket, *atomic.Int32) {
	t.Helper()
	rig.person.ended.Store(false)
	rig.writer.holdNext()
	client := rig.openBuild(t, gws.DefaultDialer, "dev", nil)
	pinged := &atomic.Int32{}
	client.conn.SetPingHandler(func(string) error {
		pinged.Add(1)
		return nil
	})
	client.read()
	socket := rig.sockets(t, 1)[0]
	if state := rig.writer.waitHeld(t); state != pickIdle {
		t.Fatalf("the new socket's writer was held at %d, want its idle pick", state)
	}
	return client, socket, pinged
}

// refuse ends the person and moves the server's clock to the socket's next check, which refuses
// them and cancels the socket's context, and waits for that end.
func (rig *refusedSocketRig) refuse(t *testing.T, socket *liveSocket) {
	t.Helper()
	rig.person.ended.Store(true)
	next := rig.fake.Now().Add(rig.served.deps.CredentialCheck)
	awaitArmedAt(t, rig.fake, "the socket's next check", next)
	rig.fake.Set(next)
	testwait.Receive(t, "the socket's context to end at the check that refused its person", socket.ctx.Done())
}

// The live socket's writer reads its context before each data frame, and once that has ended, as
// a refused check ends it, closes with 1008 and writes nothing more: no hub frame, no stream frame,
// no stream frame its pick took ahead of a hub frame, and no heartbeat's ping or frame. Go's
// select picks at random among the cases ready at once, so each row of the first, second and
// fourth holds the writer at its pick, ends the context, puts the frame where the writer finds it
// and lets the writer go, eight times: a writer that trusts the pick writes the frame about half
// the time, and passes all eight one time in 256. The taken frame's row is held at its own
// moment: once a pick has taken a stream frame ahead of a hub frame (tried up to 64 times), the
// writer is held inside the hub frame's write (heldWrites), the context ended, and the write let
// go; the page reads the hub frame, whose write began before the end, and then the close.
func TestTheLiveSocketWritesNoDataFrameOnceItsContextIsDone(t *testing.T) {
	t.Parallel()
	const rounds = 8
	hubFrame := liveRefusal("hub", "INVALID_FRAME", "a frame on the hub's queue")
	streamFrame := LiveEventFrame{Type: "event", Sub: "stream", ID: "1", Event: json.RawMessage(`{}`)}
	for _, row := range []struct {
		name  string
		ready func(t *testing.T, rig *refusedSocketRig, socket *liveSocket)
	}{
		{"a queued frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			if !socket.Send(hubFrame) {
				t.Fatal("the hub's queue took no frame")
			}
		}},
		{"a stream frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			socket.stream <- liveStreamFrame{from: &liveSubscriptionStream{socket: socket}, frame: streamFrame}
		}},
		{"the heartbeat frame", func(t *testing.T, rig *refusedSocketRig, socket *liveSocket) {
			next := rig.pings.Now().Add(defaultStreamHeartbeat)
			rig.pings.AwaitArmedAt(t, "the socket's first heartbeat", next)
			rig.pings.Set(next)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedSocketRig(t, nil)
			for round := range rounds {
				client, socket, pinged := rig.openHeld(t)
				rig.refuse(t, socket)
				row.ready(t, rig, socket)
				rig.writer.release()
				code, messages := client.closeCode(t)
				if code != gws.ClosePolicyViolation || messages != 0 || pinged.Load() != 0 {
					t.Fatalf("round %d: the socket whose context ended with %s ready closed with %d after %d frames and %d pings, want 1008 after none",
						round, row.name, code, messages, pinged.Load())
				}
				rig.sockets(t, 0)
			}
		})
	}
	t.Run("a stream frame the pick took ahead of a hub frame", func(t *testing.T) {
		t.Parallel()
		held := &heldWrites{}
		rig := newRefusedSocketRig(t, held.listen)
		client, socket, _ := rig.openHeld(t)
		for attempt := 0; ; attempt++ {
			if attempt == 64 {
				t.Fatal("in 64 picks with a hub frame and a stream frame ready the writer never took the stream frame first")
			}
			socket.Send(hubFrame)
			socket.stream <- liveStreamFrame{from: &liveSubscriptionStream{socket: socket}, frame: streamFrame}
			rig.writer.holdNext()
			rig.writer.release()
			if rig.writer.waitHeld(t) == pickTaken {
				break
			}
			// The pick took the hub frame, and both went out in order.
			client.refusal(t, "hub", "INVALID_FRAME")
			client.event(t, "stream")
		}
		held.hold(t)
		rig.writer.release()
		waitUntil(t, "the writer held inside the hub frame's write", func() bool { return held.waiting.Load() > 0 })
		rig.refuse(t, socket)
		held.release()
		client.refusal(t, "hub", "INVALID_FRAME")
		if code, messages := client.closeCode(t); code != gws.ClosePolicyViolation || messages != 0 {
			t.Fatalf("the socket whose context ended with a taken stream frame waiting closed with %d after %d more frames, want 1008 after none", code, messages)
		}
	})
}

// A frame the page sends once its socket's context has ended, as a refused check ends it, starts
// no subscription and ends none: the writer is held so the socket is still open, the page sends a
// subscribe and an unsubscribe, and then a frame of no known type, whose refusal on the hub's
// queue says the read loop has taken every frame before it. No subscription started, and once the
// writer is let go the socket closes with 1008 and writes nothing, the refusal included.
func TestTheLiveSocketTakesNoSubscribeOnceItsCredentialIsRefused(t *testing.T) {
	t.Parallel()
	rig := newRefusedSocketRig(t, nil)
	client, socket, _ := rig.openHeld(t)
	rig.refuse(t, socket)
	client.send(t, liveSubscribe("events", eventsView(), ""))
	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "events"})
	client.sendText(t, []byte(`{"type":"marker","sub":"marker"}`))
	waitUntil(t, "the refusal of the frame sent after the subscribe on the hub's queue", func() bool { return len(socket.queue) == 1 })
	rig.events.none(t, "a subscribe read once the socket's caller was refused")
	rig.writer.release()
	if code, messages := client.closeCode(t); code != gws.ClosePolicyViolation || messages != 0 {
		t.Fatalf("the refused socket closed with %d after %d frames, want 1008 after none", code, messages)
	}
}

// slowIntrospectTransport wraps http.DefaultTransport for the broker-token verifier so a row can
// hold an introspection until the row releases it or the request's context ends, or fail it
// outright to stand in for an unreachable broker.
type slowIntrospectTransport struct {
	mu      sync.Mutex
	holding bool
	started chan struct{}
	release chan struct{}
	failErr error
}

// hold holds every later introspection until the returned release runs or the request's context
// ends, signalling each held request on started.
func (tr *slowIntrospectTransport) hold(t *testing.T) (started <-chan struct{}, release func()) {
	t.Helper()
	ch := make(chan struct{}, 8)
	rel := make(chan struct{})
	tr.mu.Lock()
	tr.holding = true
	tr.started = ch
	tr.release = rel
	tr.mu.Unlock()
	release = sync.OnceFunc(func() {
		tr.mu.Lock()
		tr.holding = false
		tr.mu.Unlock()
		close(rel)
	})
	testcleanup.Add(t, release)
	return ch, release
}

// failWith makes every later introspection fail immediately with err without reaching the stub.
func (tr *slowIntrospectTransport) failWith(err error) {
	tr.mu.Lock()
	tr.failErr = err
	tr.mu.Unlock()
}

func (tr *slowIntrospectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.mu.Lock()
	holding, started, release, failErr := tr.holding, tr.started, tr.release, tr.failErr
	tr.mu.Unlock()
	if holding {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	if failErr != nil {
		return nil, failErr
	}
	return http.DefaultTransport.RoundTrip(r)
}

// heldUpgrade is a socket's upgrade a row dials while something the upgrade waits on is held
// (dialHeld): answered closes once the dial has returned, and conn, response and err are what it
// returned, read only after that close.
type heldUpgrade struct {
	answered chan struct{}
	conn     *gws.Conn
	response *http.Response
	err      error
}

// dialHeld dials the socket at url, the live socket or a document socket, with header on a
// goroutine of its own, for a row that moves the server's clock while the upgrade waits for the
// broker, with no handshake timeout of the dialer's own, as dialLive dials. The dial's connection
// closes when the test ends, which also ends a handshake still waiting for the server's answer, and
// the cleanup waits for the dial to return.
func dialHeld(t *testing.T, url string, header http.Header) *heldUpgrade {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	dialer.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(dialCtx, network, address)
		if err == nil {
			context.AfterFunc(ctx, func() { _ = conn.Close() })
		}
		return conn, err
	}
	upgrade := &heldUpgrade{answered: make(chan struct{})}
	go func() {
		defer close(upgrade.answered)
		upgrade.conn, upgrade.response, upgrade.err = dialer.DialContext(ctx, url, header)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the held upgrade's dial to return once the test ended", upgrade.answered)
	})
	return upgrade
}

// answer is what the server answered the held upgrade, its status and body, or "no response" where
// the dial got none. It reads the body, so a row asks it once, after the upgrade was answered.
func (u *heldUpgrade) answer() string {
	if u.response == nil {
		return "no response"
	}
	body, _ := io.ReadAll(u.response.Body)
	return u.response.Status + " " + strings.TrimSpace(string(body))
}

// A broker token's live-socket check has a deadline on the server's clock: no frame reaches the
// socket later than CredentialCheck (1 s) after the verifier's kept answer ends unless a fresh
// live answer has arrived by then. Holding the broker's introspection past that second closes the
// socket with contracts.LiveSocketMaxAgeClose (reopen) without waiting on the in-flight
// introspection — whether the check opened the flight itself or joined another request's — and
// delivers no frame queued after the deadline. Answering not-live inside that second closes as a
// revoke (1008); answering live inside that second keeps the socket open, and the new kept
// answer's end sets the next deadline's start. An immediately unreachable broker closes with
// contracts.LiveSocketMaxAgeClose too. A broker that holds the upgrade's own introspection past
// 2 s holds back the socket's checks, never the upgrade: the first check is armed only once the
// upgrade's verification has returned, so the upgrade is admitted when the broker answers, and
// that check falls one check later and reads the answer the upgrade left.
func TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second

	openSocket := func(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string) (*socketClient, *liveSocket) {
		t.Helper()
		presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(presented)).read()
		var socket *liveSocket
		waitUntil(t, "the live socket to register", func() bool {
			all := rig.served.liveSockets.all()
			if len(all) == 1 {
				socket = all[0]
				return true
			}
			return false
		})
		return client, socket
	}

	t.Run("slow broker past 1 s after kept end delivers no frame after the deadline and closes with reopen", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		writer := newPickHold(t)
		rig.served.liveWriterBeforePick = writer.beforePick
		caller := newBrokerCaller(t)
		const token = "a-token-whose-broker-stalls-past-the-deadline"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		askedAtOpen := rig.broker.Count()
		keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		started, release := transport.hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the broker introspection to enter the slow broker stand-in", started)

		// Inside the second after keptEnd the socket still delivers frames. The hold is armed
		// before "inside" is queued, so it catches the writer either at the idle pick after it
		// has written "inside" or at a pick before it took "inside", with "inside" still on the
		// hub's queue. In that second case the hold is armed again while the writer is held, so
		// it catches the writer's next pick and none the writer has already passed, and the
		// writer is let go: it takes "inside", writes it, and is held at the idle pick after it.
		// Each hold is armed while the writer has yet to take "inside", so the writer always
		// comes to a pick the hold catches, and no wait for the hold can last forever.
		fake.Set(keptEnd.Add(500 * time.Millisecond))
		writer.holdNext()
		if !socket.Send(liveRefusal("inside", "INVALID_FRAME", "inside the grace second")) {
			t.Fatal("the socket refused a frame inside the second after the kept answer ended")
		}
		if state := writer.waitHeld(t); state == pickTaken || len(socket.queue) > 0 {
			t.Logf("the writer was held at %d before it took \"inside\", and is held again at the pick after it", state)
			writer.holdNext()
			writer.release()
			if after := writer.waitHeld(t); after != pickIdle || len(socket.queue) != 0 {
				t.Fatalf("the writer was held at %d with %d frames queued, want its idle pick after \"inside\" with none queued",
					after, len(socket.queue))
			}
		}
		client.refusal(t, "inside", "INVALID_FRAME")

		// Hold the writer at its next idle pick, advance to keptEnd + 1 s while the broker
		// stand-in is still held, queue a frame after the deadline, and let the writer go: the
		// context must already be cancelled with errCredentialExpired so no frame goes out and
		// the socket closes with contracts.LiveSocketMaxAgeClose without waiting on the broker.
		// The hold is armed while the writer is held at its idle pick after "inside", so it
		// catches the writer's next pick and none the writer has already passed. The writer is
		// let go once "wake" is queued: it takes "wake", writes it, finds nothing queued at its
		// next pick, and is held there, so the wait for the hold cannot last forever.
		writer.holdNext()
		if !socket.Send(liveRefusal("wake", "INVALID_FRAME", "wake before deadline")) {
			t.Fatal("the socket refused the wake frame")
		}
		writer.release()
		client.refusal(t, "wake", "INVALID_FRAME")
		if state := writer.waitHeld(t); state != pickIdle || len(socket.queue) != 0 {
			t.Fatalf("after \"wake\" the writer was held at %d with %d frames queued, want its idle pick with none queued",
				state, len(socket.queue))
		}
		fake.Set(keptEnd.Add(check))
		// The check's deadline on the fake clock ends the socket here. The stand-in holds the
		// introspection until release() or until the introspection's own context ends, which the
		// rig's verifier bounds at the test's give-up (testwait.BoundArm, in introspectTimeout's
		// place); without the deadline the socket would end only there, and the wait for its end
		// below would give up. The writer is released only after the cancel and the late frame's
		// queue, so the frame cannot race the cancel.
		testwait.Receive(t, "the socket's context to end at keptEnd + 1 s while the broker is held", socket.ctx.Done())
		if got := rig.broker.Count() - askedAtOpen; got != 0 {
			t.Fatalf("the slow broker stand-in had already answered %d times before the close, want 0 (still held)", got)
		}
		socket.Send(liveRefusal("late", "INVALID_FRAME", "queued after keptEnd + 1 s"))
		writer.release()
		if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
			t.Fatalf("slow broker past 1 s closed with %d after %d frames, want %d after 0 frames",
				code, messages, contracts.LiveSocketMaxAgeClose)
		}

		// The check gave up at its deadline and left the introspection it opened running. Once
		// the broker stand-in answers, that answer is kept, so the next request on the token
		// reads it and asks the broker nothing. The rig's verifier holds that introspection until
		// the test gives up (testwait.BoundArm), so however long a busy runner takes between hold
		// and release(), the broker is reached.
		release()
		asked := askedAtOpen + 1
		waitUntil(t, "the socket check's introspection to reach the broker once released", func() bool {
			return rig.broker.Count() == asked
		})
		rec := httptest.NewRecorder()
		rig.api.ServeHTTP(rec, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("the next request on the token: status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if got := rig.broker.Count(); got != asked {
			t.Fatalf("the next request on the token brought the broker to %d introspections, want %d: it reads the answer the check's flight kept",
				got, asked)
		}
	})

	t.Run("slow broker in another request's singleflight closes at kept end + 1 s without waiting", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		cacheClock := &verifierClock{fake: clocktest.New(fake.Now())}
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
			o.Now = cacheClock.now
		}))
		caller := newBrokerCaller(t)
		const token = "a-token-whose-flight-belongs-to-another-request"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		askedBefore := rig.broker.Count()
		keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)

		for i := 1; i <= 4; i++ {
			at := opened.Add(time.Duration(i) * check)
			awaitArmedAt(t, fake, "the socket's cache-hit check", at)
			before := cacheClock.reads.Load()
			cacheClock.fake.Set(at)
			fake.Set(at)
			waitUntil(t, "the socket's cache-hit check to read the verifier's clock", func() bool {
				return cacheClock.reads.Load() > before
			})
		}

		// Expire the verifier's cache entry while the server's clock still stands short of
		// keptEnd, so another request opens the singleflight first and holds at the slow broker.
		started, release := transport.hold(t)
		cacheClock.fake.Set(keptEnd)
		whoamiDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			rec := httptest.NewRecorder()
			rig.api.ServeHTTP(rec, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
			whoamiDone <- rec
		}()
		testwait.Receive(t, "the other request's introspection to enter the slow broker stand-in", started)

		// Fire the socket's check at keptEnd; it misses the cache and joins the in-flight
		// singleflight with deadline keptEnd + 1 s.
		awaitArmedAt(t, fake, "the socket's check at keptEnd", keptEnd)
		beforeReads := cacheClock.reads.Load()
		fake.Set(keptEnd)
		waitUntil(t, "the socket's check at keptEnd to miss the cache and join the flight", func() bool {
			return cacheClock.reads.Load() > beforeReads
		})

		// Advancing to keptEnd + 1 s closes the socket with reopen while the other request is
		// still waiting on the slow broker.
		fake.Set(keptEnd.Add(check))
		testwait.Receive(t, "the socket's context to end at keptEnd + 1 s while the other request's flight is held", socket.ctx.Done())
		if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
			t.Fatalf("joined slow flight closed with %d after %d frames, want %d after 0 frames",
				code, messages, contracts.LiveSocketMaxAgeClose)
		}
		select {
		case rec := <-whoamiDone:
			t.Fatalf("the other request returned early (%d) while the broker stand-in was still held", rec.Code)
		default:
		}
		// The broker answers here. The rig's verifier holds the introspection until the test
		// gives up (testwait.BoundArm, in introspectTimeout's place), so the broker's answer
		// reaches the other request however long a busy runner takes between the hold and the
		// release().
		release()
		rec := testwait.Receive(t, "the other request to finish once the broker answers", whoamiDone)
		if rec.Code != http.StatusOK {
			t.Fatalf("the other request after release: status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if got := rig.broker.Count() - askedBefore; got != 1 {
			t.Fatalf("joined flight sent %d introspections to the broker, want 1", got)
		}
	})

	t.Run("not-live inside the second closes as a revoke (1008)", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := newBrokerCaller(t)
		const token = "a-token-revoked-inside-the-second"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client, _ := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)

		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		rig.broker.Says(token, ciphertoken.Introspection{Active: false})
		started, release := transport.hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the introspection to reach the broker stand-in", started)

		// The rig's verifier holds the introspection until the test gives up (testwait.BoundArm,
		// in introspectTimeout's place), so the broker's answer reaches it however long a busy
		// runner takes between hold and release().
		fake.Set(keptEnd.Add(500 * time.Millisecond))
		release()
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("not-live inside the second closed with %d %q, want 1008", closed.Code, closed.Text)
		}
	})

	t.Run("live inside the second keeps the socket open and starts the next deadline from the new kept end", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := newBrokerCaller(t)
		const token = "a-token-renewed-inside-the-second"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client, socket := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)

		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		started, release := transport.hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the first renewal introspection to reach the broker stand-in", started)

		// Answer live at keptEnd + 500 ms so the new kept answer ends at keptEnd + 5.5 s. The
		// rig's verifier holds the introspection until the test gives up (testwait.BoundArm, in
		// introspectTimeout's place), so the broker's answer reaches it however long a busy runner
		// takes between hold and release().
		renewedAt := keptEnd.Add(500 * time.Millisecond)
		nextKeptEnd := renewedAt.Add(ciphertoken.AffirmativeCacheTTL)
		fake.Set(renewedAt)
		release()
		awaitSocketKeptEnd(t, socket, nextKeptEnd, "the renewed live answer to reach the socket's check")
		if !socket.Send(liveRefusal("still-open", "INVALID_FRAME", "after live renewal")) {
			t.Fatal("the socket closed after a live answer arrived inside the second")
		}
		client.refusal(t, "still-open", "INVALID_FRAME")

		// Checks at +6 s .. +10 s hit the renewed cache; after +10 s the socket wakes at
		// nextKeptEnd (+10.5 s) rather than waiting until +11 s, so drive +6 s .. +9 s with
		// socketChecksResolve, then +10 s directly, and wait for the check armed at nextKeptEnd
		// alone, which a socket that did not wake there never arms. That check fires the
		// introspection before its +11.5 s deadline.
		lastHit := keptEnd.Add(5 * check)
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, keptEnd.Add(check), lastHit, check, client.open, "the broker token's live socket")
		beforeReads := rig.verifierClock.reads.Load()
		fake.Set(lastHit)
		waitUntil(t, "the +10 s check to read the renewed cache entry", func() bool {
			return rig.verifierClock.reads.Load() > beforeReads
		})
		started2, _ := transport.hold(t)
		awaitArmedAt(t, fake, "the check at the renewed kept answer's end", nextKeptEnd)
		fake.Set(nextKeptEnd)
		testwait.Receive(t, "the second renewal introspection to reach the slow broker stand-in", started2)
		fake.Set(nextKeptEnd.Add(check))
		testwait.Receive(t, "the socket's context to end at the renewed kept end + 1 s while the broker is held", socket.ctx.Done())
		if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
			t.Fatalf("second slow introspection closed with %d after %d frames, want %d after 0 frames",
				code, messages, contracts.LiveSocketMaxAgeClose)
		}
	})

	t.Run("unreachable broker closes with reopen", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := newBrokerCaller(t)
		const token = "a-token-whose-broker-is-unreachable"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
		client, _ := openSocket(t, rig, caller, token)
		keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)

		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		transport.failWith(io.ErrUnexpectedEOF)
		fake.Set(keptEnd)
		if closed := client.closeError(t); closed.Code != contracts.LiveSocketMaxAgeClose {
			t.Fatalf("unreachable broker closed with %d %q, want %d", closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose)
		}
	})

	t.Run("slow broker past 2 s at the upgrade admits it and its first check falls one check after", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		transport := &slowIntrospectTransport{}
		rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
			o.HTTP = &http.Client{Transport: transport}
		}))
		caller := newBrokerCaller(t)
		const token = "a-token-whose-broker-stalls-at-the-upgrade"
		rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))

		// The verifier keeps no answer for the token yet, so the upgrade's verification opens
		// the token's introspection, which the stand-in holds.
		started, release := transport.hold(t)
		upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))
		testwait.Receive(t, "the upgrade's introspection to enter the slow broker stand-in", started)

		// While the broker holds the upgrade, no check of its socket may be armed: one armed then
		// would fire at 1 s, join the upgrade's introspection with its deadline at 2 s, and there
		// cancel the socket's context, the parent of the upgrade's own, so the upgrade would be
		// answered 503 BROKER_UNAVAILABLE. Read the server's clock for one after the span below,
		// then move it 2.5 s past the open in one step.
		testwait.Span(t, 300*time.Millisecond, "the socket's check goroutine starts before the upgrade's handler, and nothing "+
			"orders the moment it would arm its first check against the stand-in's signal: it sets no state before "+
			"that arm, no later action of the server follows it, and synctest does not reach the server's real "+
			"sockets. The span gives a check armed while the upgrade waits the time to arm, and its absence is "+
			"then read from the server's clock")
		answeredAt := opened.Add(2*check + check/2)
		if armed := fake.Armed(); slices.ContainsFunc(armed, func(at time.Time) bool { return !at.After(answeredAt) }) {
			t.Fatalf("a check of the socket is armed (%v) while its upgrade's verification still waits for the broker, want none before the upgrade is answered", armed)
		}
		fake.Set(answeredAt)

		// The rig's verifier holds the introspection until the test gives up (testwait.BoundArm,
		// in introspectTimeout's place), so the broker's answer reaches the upgrade however long a
		// busy runner takes between hold and release().
		release()
		testwait.Receive(t, "the server's answer to the upgrade once the broker answers", upgrade.answered)
		if upgrade.err != nil {
			t.Fatalf("the upgrade the broker held past 2 s was answered %s (%v), want 101: no check of its socket may end it while its verification waits for the broker", upgrade.answer(), upgrade.err)
		}
		client := newSocketClient(upgrade.conn).read()
		socket := registeredLiveSocket(t, rig)
		if !socket.Send(liveRefusal("admitted", "INVALID_FRAME", "after the held upgrade")) {
			t.Fatal("the socket admitted after the held upgrade refused a frame")
		}
		client.refusal(t, "admitted", "INVALID_FRAME")

		// The upgrade's verification left the broker's answer kept from answeredAt for 5 s, and
		// the socket's first check falls one check after that verification returned, where it
		// reads that kept answer and asks the broker nothing.
		awaitSocketKeptEnd(t, socket, answeredAt.Add(ciphertoken.AffirmativeCacheTTL), "the kept answer the upgrade's verification left")
		// The socket's age (liveSocketAge) runs on the same clock. It is armed as the upgrade
		// returns, often before the first check, and falls at least contracts.LiveSocketMinAge after
		// answeredAt, so the row waits for a deadline before it; Armed lists deadlines earliest first.
		first := answeredAt.Add(check)
		aged := answeredAt.Add(contracts.LiveSocketMinAge)
		armed := testwait.Until(t, "the socket's first check armed, before its age at "+aged.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, len(armed) > 0 && armed[0].Before(aged)
		})
		if !armed[0].Equal(first) {
			t.Fatalf("the socket's first check is armed for %s, want %s, one check after the upgrade's verification returned (deadlines armed: %v)",
				armed[0].Format(time.RFC3339Nano), first.Format(time.RFC3339Nano), armed)
		}
		asked := rig.broker.Count()
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, first, first.Add(check), check, client.open, "the broker token's live socket")
		if got := rig.broker.Count(); got != asked {
			t.Fatalf("the socket's first check brought the broker to %d introspections, want %d: it reads the answer the upgrade left", got, asked)
		}
	})
}

// A request that joins the introspection a broker token's socket check opened gets the broker's
// answer, not the check's deadline. The check wakes at the verifier's kept answer's end, so it is
// usually the first caller after that end and opens the single flight, under a context that ends
// one check later (callerStillResolves). A request on the same token in that second joins the
// flight. When the broker answers after the check's deadline but inside introspectTimeout, the
// check closes its socket for a reopen, as it must, and the joined request still waits for the
// broker and is answered 200: the check's own deadline ends the check's wait alone, as the identity
// cache's joined reads outlive the request that started them (identity.Cache.JoinToken).
//
// The server's bound on a check (socketCheckBound) is an hour, so only the check's own deadline
// can close the socket. The rig's verifier arms each introspection at the test's give-up
// (testwait.BoundArm, in introspectTimeout's place), as a test that asks its own stub broker does
// (docs/testing/a-product-bound-a-test-does-not-measure.md), so the broker's answer reaches the
// joined request however long a busy runner takes between the hold and the release.
//
// Control: brokerTokenStillLive's check with no deadline of its own (its context a
// context.WithCancel of the request's, not the clock's WithDeadline) waits for the held broker
// with the joined request, so the socket stays open past the kept answer's end + 1 s and the row
// gives up waiting for its context to end.
func TestARequestJoinedToASocketChecksIntrospectionGetsTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-socket-check-opens-the-flight"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(presented)).read()
	var socket *liveSocket
	waitUntil(t, "the live socket to register", func() bool {
		all := rig.served.liveSockets.all()
		if len(all) == 1 {
			socket = all[0]
			return true
		}
		return false
	})
	askedBefore := rig.broker.Count()
	keptEnd := opened.Add(ciphertoken.AffirmativeCacheTTL)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")

	// The socket's check at the kept answer's end misses the cache and opens the flight, which the
	// broker stand-in holds.
	started, release := transport.hold(t)
	fake.Set(keptEnd)
	testwait.Receive(t, "the socket check's introspection to enter the slow broker stand-in", started)

	// A request on the same token inside that second misses the cache and joins the flight.
	whoami := caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
	beforeReads := rig.verifierClock.reads.Load()
	whoamiDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		rig.api.ServeHTTP(rec, whoami)
		whoamiDone <- rec
	}()
	waitUntil(t, "the request to miss the verifier's cache and join the socket check's flight", func() bool {
		return rig.verifierClock.reads.Load() > beforeReads
	})

	// The check's deadline passes while the broker is still held: the socket closes for a reopen.
	fake.Set(keptEnd.Add(check))
	testwait.Receive(t, "the socket's context to end at the kept answer's end + 1 s while the broker is held", socket.ctx.Done())
	if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
		t.Fatalf("the socket closed with %d after %d frames, want %d after 0 frames", code, messages, contracts.LiveSocketMaxAgeClose)
	}
	select {
	case rec := <-whoamiDone:
		t.Fatalf("the request joined to the socket check's introspection was answered %d %s when the check's deadline passed, want it to wait for the broker's answer", rec.Code, rec.Body.String())
	default:
	}

	release()
	rec := testwait.Receive(t, "the joined request to be answered once the broker answers", whoamiDone)
	if rec.Code != http.StatusOK {
		t.Fatalf("the request joined to the socket check's introspection: status=%d body=%s, want 200, the broker's live answer", rec.Code, rec.Body.String())
	}
	if got := rig.broker.Count() - askedBefore; got != 1 {
		t.Fatalf("the socket check and the joined request sent %d introspections to the broker, want 1", got)
	}
}

// A broker token's live socket whose check reads the verifier's kept answer before that answer's
// end U and returns after it checks once more at once: the end it took has passed when it
// returns, and the next check on the interval would find the answer gone with almost none of its
// deadline (brokerTokenStillLive: U plus CredentialCheck) left for the broker. The checks fall
// half a second off U's whole seconds: a request on the token half a second before the open
// leaves the answer the upgrade reads, kept until U, so the checks fall at U - 0.5 s and
// U + 0.5 s. The check at U - 0.5 s is held in its read of the verifier's clock
// (verifierClock.hold), which answers U - 0.5 s once let go, while the fake moves to U. With the
// clock still at U, that check and one more return, the second having asked the broker, whose
// fresh answer moves the socket's kept end to U + 5 s, and the check after is armed at U + 1 s.
//
// Control: a wake at the kept end only while that end is still to come (until.After(now)) arms
// the next check at U + 0.5 s, and the row gives up waiting for the fresh kept end.
func TestABrokerSocketWhoseKeptAnswerEndsDuringACheckIsCheckedAtOnceOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-kept-answer-ends-during-a-check"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, warmed))
	warm := httptest.NewRecorder()
	rig.api.ServeHTTP(warm, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if warm.Code != http.StatusOK {
		t.Fatalf("the request that leaves the verifier's answer kept: status=%d body=%s, want 200", warm.Code, warm.Body.String())
	}
	kept := warmed.Add(ciphertoken.AffirmativeCacheTTL)
	opened := warmed.Add(check / 2)
	fake.Set(opened)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade read")
	held := kept.Add(-check / 2)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), held, check, client.open, "the broker token's live socket")

	release := rig.verifierClock.hold(t, held)
	checked, asked, reads := rig.served.heartbeatChecks.Load(), rig.broker.Count(), rig.verifierClock.reads.Load()
	fake.Set(held)
	waitUntil(t, "the check half a second before the kept end to read the verifier's clock", func() bool {
		return rig.verifierClock.reads.Load() > reads
	})
	fake.Set(kept)
	release()
	awaitSocketKeptEnd(t, socket, kept.Add(ciphertoken.AffirmativeCacheTTL), "the check at the kept end to take the broker's fresh answer")
	if ended(socket.ctx.Done()) {
		t.Fatalf("the live socket ended (%v) at its kept end, want it open on the broker's fresh answer", context.Cause(socket.ctx))
	}
	waitUntil(t, "the held check and the one at the kept end to return", func() bool {
		return rig.served.heartbeatChecks.Load() >= checked+2
	})
	awaitArmedAt(t, fake, "the check one check after the kept end", kept.Add(check))
	if got := rig.served.heartbeatChecks.Load() - checked; got != 2 {
		t.Fatalf("%d checks returned with the clock at the kept end, want 2: the held one and one at once after it", got)
	}
	if got := rig.broker.Count() - asked; got != 1 {
		t.Fatalf("the checks around the kept end sent %d introspections to the broker, want 1", got)
	}
	if !client.open() {
		t.Fatalf("the page's live socket closed at its kept end: %v", client.err)
	}
}

// A broker token's live socket whose kept end U no check refreshes is checked once at U and then
// on its interval, never in a spin: a check that began at or after an end can only take it again,
// so the check after the one at U is armed a whole check after it. The row stands in a check that
// counts its calls and leaves the kept end as the upgrade's verification left it, set before the
// socket opens, and moves the server's clock to U and to U + 1 s, each once that check has been
// armed. The server reads its clock a quarter check past the fake its timers run on
// (serverReadsAhead), as a real clock is read after the timer that woke it fell due, so a check
// re-armed for the moment the server reads is armed past the fake's moment rather than fired at
// once. The server counts a check that admits its caller once it has armed the check after it
// (whileCallerResolves), so the row reads what is armed once each check has returned.
//
// Control: a wake at once at every kept end that has passed, whenever the check that found it
// began, arms the check after the one at U a quarter check past U, and the row fails at its read
// of what is armed.
func TestABrokerSocketWhoseKeptEndNoCheckRefreshesIsCheckedOnceNotInASpin(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake, serverReadsAhead(check/4))
	var asked atomic.Int64
	rig.served.brokerTokenCheck = func(*http.Request) error {
		asked.Add(1)
		return nil
	}
	caller := newBrokerCaller(t)
	const token = "a-token-whose-kept-end-no-check-refreshes"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
	socket := registeredLiveSocket(t, rig)
	kept := opened.Add(ciphertoken.AffirmativeCacheTTL)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification left")
	if at := checkedThrough(t, rig.served, fake, opened.Add(check), 4, check, 1); !at.Equal(kept) {
		t.Fatalf("the check after the open's first four is armed for %s, want the kept end %s", at.Format(time.RFC3339Nano), kept.Format(time.RFC3339Nano))
	}
	checkAt := func(at time.Time) {
		t.Helper()
		checked := rig.served.heartbeatChecks.Load()
		fake.Set(at)
		checksReturn(t, rig.served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1, nil)
		if armed, after := fake.Armed(), at.Add(check); !slices.ContainsFunc(armed, after.Equal) {
			t.Fatalf("once the socket's check at %s returned the server's clock has timers armed for %v, want one at %s: the check after it a whole check later, not at once",
				at.Format(time.RFC3339Nano), armed, after.Format(time.RFC3339Nano))
		}
	}
	before := asked.Load()
	checkAt(kept)
	if got := asked.Load() - before; got != 1 {
		t.Fatalf("the socket's check was asked %d times with the clock at its kept end, want once", got)
	}
	checkAt(kept.Add(check))
	if got := asked.Load() - before; got != 2 {
		t.Fatalf("the socket's check was asked %d times from its kept end to one check after, want twice: once at each", got)
	}
	if !client.open() {
		t.Fatalf("the page's live socket closed past its kept end: %v", client.err)
	}
}

// holdViewerGate holds the live socket's sight gate in its viewer read: an ACCESS EXCLUSIVE lock
// on project_access, which the read's statement names (access.Resolve's VisibleProjectsSQL, through
// accessrule.PersonSeesProjectSQL) and which nothing else the gate's rows run reads or writes: not
// the resolution of a sign-in or a broker token, not a broker token's session tie
// (access.TieSession), not a sign-out's writes and not a check's reads. It answers once a backend of
// the test's own database waits on a lock (lockWaiters), which is that read, and the release.
func holdViewerGate(t *testing.T, database *store.Store, upgrade func() *heldUpgrade) (*heldUpgrade, func()) {
	t.Helper()
	release := holdLock(t, database, `lock table project_access in access exclusive mode`)
	held := upgrade()
	waitUntil(t, "the live upgrade's viewer read to wait on the lock of project_access", func() bool {
		return ended(held.answered) || lockWaiters(t, database) > 0
	})
	if ended(held.answered) {
		t.Fatalf("the live upgrade was answered (%v) before its viewer read waited on the lock", held.err)
	}
	return held, release
}

// requireUpgradeRefused fails unless upgrade, answered, was refused with status and code and no
// live socket of served opened for it.
func requireUpgradeRefused(t *testing.T, served *server, upgrade *heldUpgrade, status int, code, what string) {
	t.Helper()
	if upgrade.err == nil {
		_ = upgrade.conn.Close()
		t.Fatalf("%s was answered 101, want %d %s", what, status, code)
	}
	if upgrade.response == nil {
		t.Fatalf("%s: %v with no response, want %d %s", what, upgrade.err, status, code)
	}
	body, _ := io.ReadAll(upgrade.response.Body)
	if got := responseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBuffer(body)}); upgrade.response.StatusCode != status || got != code {
		t.Fatalf("%s was answered %d %s, want %d %s", what, upgrade.response.StatusCode, body, status, code)
	}
	if open := served.liveSockets.all(); len(open) != 0 {
		t.Fatalf("%s was refused with %d live sockets registered, want none", what, len(open))
	}
}

// liveUpgradeHeld dials the live socket of rig's server with caller's proof of token, with its
// viewer read held (holdViewerGate).
func liveUpgradeHeld(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string) (*heldUpgrade, func()) {
	t.Helper()
	return holdViewerGate(t, rig.database, func() *heldUpgrade {
		return dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))
	})
}

// A sign-in's live socket is checked from its gate's resolution of its caller, beside the gate's
// read of the caller's viewer (liveSocketViewer), so a sign-out while that read waits refuses the
// upgrade by the socket's own bound. On B, checkPerson's cookie dials the live socket while the read
// waits (holdViewerGate); the first check is armed one check after the open, the sign-out commits
// through A, and B's clock moves a check at a time to the end of B's entry for the sign-in, whose
// check refuses it. The upgrade is then refused 401 NO_IDENTITY, what a request with the cookie is
// answered, while the read still waits.
//
// Control: the resolution signalled after the viewer read arms no check while it waits, and the
// row gives up waiting for the first; the read's own error answered in place of the check's
// refusal answers 500 INTERNAL.
func TestASignInsLiveUpgradeIsCheckedWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	opened := pair.b.clock.Now()
	upgrade, release := holdViewerGate(t, pair.database, func() *heldUpgrade {
		return dialHeld(t, pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), pair.cookie)
	})
	awaitArmedAt(t, pair.b.clock, "the upgrade's first check while its viewer read waits", opened.Add(check))
	pair.a.signOut(t)
	next := opened.Add(identity.IdentityCacheTTL)
	socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, nil, "the signed-out cookie's live upgrade")
	pair.b.clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.b.served, upgrade, http.StatusUnauthorized, "NO_IDENTITY", "the signed-out cookie's live upgrade")
	release()
}

// A personal token's live upgrade is checked while its viewer gate's read waits, as a sign-in's
// is: the token is revoked through A, B's clock moves a check at a time to the end of B's entry for
// the token, whose check refuses it, and the upgrade is refused 401 TOKEN_REVOKED, what a request
// with the token is answered.
//
// Control: socketCheckRefusal answering every end but a sign-in's (ErrNoIdentity) as
// errCheckPastBound, planted after its brokerTokenRefusal case and before its last return, answers
// 500 INTERNAL, which the sign-in and broker-token rows do not see.
func TestAPersonalTokensLiveUpgradeIsCheckedWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	id, secret := pair.mint(t, map[string]any{"name": "the gate's token", "scopes": []string{model.ScopePerson}})
	opened := pair.b.clock.Now()
	upgrade, release := holdViewerGate(t, pair.database, func() *heldUpgrade {
		return dialHeld(t, pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), withBearer(secret))
	})
	awaitArmedAt(t, pair.b.clock, "the upgrade's first check while its viewer read waits", opened.Add(check))
	if response := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	next := opened.Add(identity.IdentityCacheTTL)
	socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, nil, "the revoked token's live upgrade")
	pair.b.clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.b.served, upgrade, http.StatusUnauthorized, "TOKEN_REVOKED", "the revoked personal token's live upgrade")
	release()
}

// A broker token's live socket is checked from its gate's resolution on, beside the gate's viewer
// read, waking at the kept end U as an open socket does, so a revoke at the broker while that read
// waits refuses the upgrade 401 BROKER_TOKEN_NOT_ACTIVE, what a request with the token is answered
// (brokerTokenRefusal). The read waits (holdViewerGate) while the server's clock moves a check at a
// time to U, where the check asks the broker, which answers that it no longer holds the token live.
//
// Control: the resolution signalled after the viewer read gives up waiting for the first check;
// the read's own error, or the check's raw ciphertoken.ErrNotActive, answers 500 INTERNAL.
func TestABrokerTokensLiveUpgradeIsCheckedAtItsKeptEndWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-revoked-while-its-viewer-gate-waits"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(ciphertoken.AffirmativeCacheTTL)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	fake.Set(kept)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, rig.served, upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the revoked broker token's live upgrade")
	release()
}

// A broker token's check that has no answer from the broker by its deadline (the kept end U plus
// CredentialCheck, brokerTokenStillLive) while the gate's viewer read waits refuses the upgrade
// 500 INTERNAL, a fault of the server's, never the 401 NO_IDENTITY that the check's error
// (identity.ErrCredentialExpired) would give: nobody judged the token. The bound on a check
// (socketCheckBound) is an hour, so only that deadline ends the check, and the broker holds the
// check's introspection at U (slowIntrospectTransport) while the server's clock moves to the
// deadline.
//
// Control: the check's identity.ErrCredentialExpired answered as it is gives 401 NO_IDENTITY.
func TestALiveUpgradeWhoseBrokerCheckHasNoAnswerWhileItsViewerGateWaitsIsRefused500(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-broker-stalls-while-its-viewer-gate-waits"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(ciphertoken.AffirmativeCacheTTL)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	started, answer := transport.hold(t)
	fake.Set(kept)
	testwait.Receive(t, "the check's introspection to reach the held broker", started)
	fake.Set(kept.Add(check))
	testwait.Receive(t, "the upgrade's answer once its check's deadline passed", upgrade.answered)
	requireUpgradeRefused(t, rig.served, upgrade, http.StatusInternalServerError, "INTERNAL", "the live upgrade whose check had no answer")
	answer()
	release()
}

// A check that passes its bound (socketCheckBound, short here) unanswered while the gate's viewer
// read waits refuses the upgrade 500 INTERNAL, as a request whose read had no answer in time
// is answered. The row stands in a check, set before the socket opens, that waits for its context.
//
// Control: the resolution signalled after the viewer read gives up waiting for the first check.
func TestALiveUpgradeWhoseCheckPassesItsBoundWhileItsViewerGateWaitsIsRefused500(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	rig.served.socketCheckBound = 200 * time.Millisecond
	rig.served.brokerTokenCheck = func(r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}
	caller := newBrokerCaller(t)
	const token = "a-token-whose-check-passes-its-bound-while-its-viewer-gate-waits"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	awaitArmedAt(t, fake, "the upgrade's first check while its viewer read waits", opened.Add(check))
	fake.Set(opened.Add(check))
	testwait.Receive(t, "the upgrade's answer once its check passed its bound", upgrade.answered)
	requireUpgradeRefused(t, rig.served, upgrade, http.StatusInternalServerError, "INTERNAL", "the live upgrade whose check passed its bound")
	release()
}

// A check beside the gate's viewer read that finds the caller still resolving costs a sound upgrade
// nothing. As in TestABrokerTokensLiveUpgradeIsCheckedAtItsKeptEndWhileItsViewerGateWaits, the
// checks run to the kept end U with the read held, but there the broker answers live, keeping the
// answer until U' = U + 5 s; the lock then goes, the upgrade answers 101, the socket registers
// with U' as its kept end, and its check at U + 1 s finds the caller still resolving.
func TestALiveUpgradeCheckedWhileItsViewerGateWaitsOpensOnTheChecksAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-renewed-while-its-viewer-gate-waits"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	kept := opened.Add(ciphertoken.AffirmativeCacheTTL)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	checked, asked := rig.served.heartbeatChecks.Load(), rig.broker.Count()
	fake.Set(kept)
	checksReturn(t, rig.served, "the check at the kept end to return", checked, 1, nil)
	if got := rig.broker.Count() - asked; got != 1 {
		t.Fatalf("the check at the kept end sent %d introspections to the broker, want 1", got)
	}
	awaitArmedAt(t, fake, "the check one check after the kept end", kept.Add(check))
	if ended(upgrade.answered) {
		t.Fatalf("the upgrade was answered (%v) while its viewer read waited on the lock", upgrade.err)
	}
	release()
	testwait.Receive(t, "the upgrade's answer once its viewer read went on", upgrade.answered)
	if upgrade.err != nil {
		t.Fatalf("the live upgrade whose check found its caller live beside the gate was answered %s (%v), want 101", upgrade.answer(), upgrade.err)
	}
	client := newSocketClient(upgrade.conn).read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept.Add(ciphertoken.AffirmativeCacheTTL), "the kept end the check at U took from the broker")
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, kept.Add(check), kept.Add(2*check), check, client.open, "the live socket opened beside its checks")
	if !client.open() {
		t.Fatalf("the live socket opened beside its checks closed at its next check: %v", client.err)
	}
}

// heldProofStore is a DPoP replay store that records every proof as fresh, as countingProofStore
// does, and holds the spend holdNext arms: it signals entered, then waits for the release
// holdNext answers.
type heldProofStore struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func newHeldProofStore() *heldProofStore {
	return &heldProofStore{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *heldProofStore) CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error) {
	if s.armed.CompareAndSwap(true, false) {
		s.entered <- struct{}{}
		<-s.release
	}
	return false, nil
}

// holdNext holds the next spend until the release it answers runs, which the test's cleanup runs
// too.
func (s *heldProofStore) holdNext(t *testing.T) (release func()) {
	t.Helper()
	s.armed.Store(true)
	release = sync.OnceFunc(func() { close(s.release) })
	testcleanup.Add(t, release)
	return release
}

// A broker token's live upgrade whose kept answer ends while it spends its proof is admitted on
// the broker's fresh answer: the upgrade's verification read the answer the broker gave it, kept
// until U, and the socket keeps that end, passed by the time the upgrade has resolved its caller,
// so the sight gate asks the broker afresh before it answers (brokerTokenLiveAtUpgrade), waiting a
// whole check for that answer however long before then U passed, and a sound token is admitted.
// The verifier's clock moves to U, or to two checks past U, while the proof store holds the
// upgrade's spend (heldProofStore); let go, the upgrade is answered 101 once one introspection has
// asked the broker, whose fresh answer has moved the socket's kept end five seconds on, and the
// socket's first check is armed one check after the upgrade.
//
// Control: brokerTokenActor setting the socket's kept end to the zero time, as a read of the
// verifier's cache after the spend finds when the answer has ended there, admits both upgrades
// with nothing asked, and both subtests fail at the count of introspections. Control:
// brokerTokenLiveAtUpgrade asking through brokerTokenStillLive, whose wait ends one check past the
// kept end, in place of one check from now, asks nothing two checks past U, and that upgrade is
// answered 500 INTERNAL.
func TestABrokerSocketWhoseKeptAnswerEndsDuringItsUpgradesSpendIsCheckedAtOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, row := range []struct {
		name string
		// past is how long before the spend returns the kept answer ended.
		past time.Duration
	}{
		{"the kept answer ends as the spend returns", 0},
		{"the kept answer ended two checks before the spend returns", 2 * check},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			spends := newHeldProofStore()
			rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) { o.Replay = spends }))
			caller := newBrokerCaller(t)
			const token = "a-token-whose-kept-answer-ends-during-its-upgrades-spend"
			rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
			release := spends.holdNext(t)
			upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
				presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))
			testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
			asked := rig.broker.Count()
			admitted := opened.Add(ciphertoken.AffirmativeCacheTTL + row.past)
			fake.Set(admitted)
			release()
			testwait.Receive(t, "the upgrade's answer once its spend returned", upgrade.answered)
			if upgrade.err != nil {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered %s (%v), want 101", row.past, upgrade.answer(), upgrade.err)
			}
			if got := rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered 101 after %d introspections since the spend, want 1: the broker's fresh answer before the 101", row.past, got)
			}
			client := newSocketClient(upgrade.conn).read()
			socket := registeredLiveSocket(t, rig)
			kept, ok := socket.ctx.Value(brokerSocketKeptKey{}).(*brokerSocketKept)
			if !ok {
				t.Fatal("the live socket's context carries no brokerSocketKept")
			}
			if got, fresh := kept.get(), admitted.Add(ciphertoken.AffirmativeCacheTTL); !got.Equal(fresh) {
				t.Fatalf("the live socket opened with its kept end at %s, want %s, the end of the broker's fresh answer at the upgrade", got.Format(time.RFC3339Nano), fresh.Format(time.RFC3339Nano))
			}
			awaitArmedAt(t, fake, "the socket's first check, one check after the upgrade", admitted.Add(check))
			if !client.open() {
				t.Fatalf("the page's live socket closed before its first check: %v", client.err)
			}
		})
	}
}

// pastKeptEndUpgrade is a broker token's upgrade of one socket held in its fresh ask of the broker
// (upgradeAskingAfresh): its rig, the server's and the verifier's clock, the token, the upgrade,
// the moment the upgrade resolved its caller, and the release of the broker's hold on the ask.
type pastKeptEndUpgrade struct {
	rig      *documentSocketTokenRig
	fake     *clocktest.Fake
	token    string
	upgrade  *heldUpgrade
	resolved time.Time
	answer   func()
}

// upgradeAskingAfresh dials a broker token's upgrade of the live socket, or of the document socket
// of a spec it creates where document holds, on a rig whose proof store holds the spend holdNext
// arms (heldProofStore) and whose broker holds the introspections hold arms
// (slowIntrospectTransport), with an hour's bound on a check (socketCheckBound) so that only the
// server's clock ends one. The upgrade goes to a server of the rig's mux of its own, which reads
// the id of the goroutine that serves it (goroutinetest.ID). The proof store holds the upgrade's
// spend while the clock moves half a check past U, the end of the answer the upgrade's
// verification read, so the upgrade resolves its caller with that end passed; the broker then
// holds every introspection, and the spend is let go. It returns once an ask has reached the
// broker and the upgrade's goroutine is parked in its wait for its fresh ask
// (brokerTokenLiveAtUpgrade), which it leaves only with that ask's answer: an upgrade answered
// before it parks there was admitted with no fresh answer, and fails the row at once.
func upgradeAskingAfresh(t *testing.T, check time.Duration, document bool) *pastKeptEndUpgrade {
	t.Helper()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	spends, transport := newHeldProofStore(), &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.Replay = spends
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	path := liveSocketPattern
	if document {
		rig.createSpec(t)
		path = "/ws/doc/" + rig.artifactID
	}
	goroutines := make(chan uint64, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goroutines <- goroutinetest.ID()
		rig.api.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-kept-answer-ends-before-its-upgrade-resolves-its-caller"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	releaseSpend := spends.holdNext(t)
	upgrade := dialHeld(t, "ws"+strings.TrimPrefix(server.URL, "http")+path,
		presentedHeaders(caller.presenting(t, http.MethodGet, path, token, nil)))
	served := testwait.Receive(t, "the upgrade's goroutine to start", goroutines)
	testwait.Receive(t, "the upgrade's spend of its proof", spends.entered)
	resolved := opened.Add(ciphertoken.AffirmativeCacheTTL + check/2)
	fake.Set(resolved)
	started, answer := transport.hold(t)
	releaseSpend()
	testwait.Receive(t, "an ask of the broker once the upgrade's spend returned", started)
	awaitParked(t, "the upgrade's goroutine", served, "chan receive", "api.(*server).brokerTokenLiveAtUpgrade", func() string {
		if ended(upgrade.answered) {
			return fmt.Sprintf("the upgrade whose kept answer ended before it resolved its caller was answered %s (%v) while the broker held an ask, want it held for the broker's fresh answer", upgrade.answer(), upgrade.err)
		}
		return ""
	})
	return &pastKeptEndUpgrade{rig: rig, fake: fake, token: token, upgrade: upgrade, resolved: resolved, answer: answer}
}

// A broker token's upgrade whose kept answer U ended before it resolved its caller, as where its
// proof's spend outlasted it, is refused 401 BROKER_TOKEN_NOT_ACTIVE, the refusal a request with
// the token gets, once the broker's fresh answer says the token is no longer live: the upgrade
// waits for that answer before anything admits it (brokerTokenLiveAtUpgrade), so no 101 and no
// frame goes out on the answer that ended. Each socket's upgrade is held in its fresh ask
// (upgradeAskingAfresh), and the broker then answers that it no longer holds the token live, the
// one introspection since the spend.
//
// Control: an upgrade admitted with no fresh ask (brokerTokenLiveAtUpgrade asking nothing), whose
// socket's first check asks the broker at once beside the gate, is answered 101 while the broker
// holds that check, and both subtests fail at their wait for the park.
func TestABrokerUpgradeWhoseKeptAnswerEndedBeforeItsCallerResolvedIsRefusedOnTheBrokersRevoke(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, socket.document)
			asked := held.rig.broker.Count()
			held.rig.broker.Says(held.token, ciphertoken.Introspection{Active: false})
			held.answer()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", held.upgrade.answered)
			requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the upgrade on a token the broker revoked")
			if got := held.rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade on a token the broker revoked sent %d introspections to the broker once its spend returned, want 1, its fresh ask", got)
			}
		})
	}
}

// A broker token's upgrade whose kept answer U ended before it resolved its caller is refused
// 500 INTERNAL, a fault of the server's, once one check has passed on the server's clock from its
// resolution with no fresh answer from the broker, and is held until then: no 101 and no frame
// goes out while the broker is asked (brokerTokenLiveAtUpgrade). Each socket's upgrade is held in
// its fresh ask (upgradeAskingAfresh), and the server's clock moves one check past the upgrade's
// resolution with the broker still holding that ask.
//
// Control: an upgrade admitted with no fresh ask (brokerTokenLiveAtUpgrade asking nothing), whose
// socket's first check asks the broker at once beside the gate, is answered 101 while the broker
// holds that check, and both subtests fail at their wait for the park.
func TestABrokerUpgradeWhoseKeptAnswerEndedBeforeItsCallerResolvedIsRefused500WithNoFreshAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, socket.document)
			held.fake.Set(held.resolved.Add(check))
			testwait.Receive(t, "the upgrade's answer once one check passed from its resolution with the broker held", held.upgrade.answered)
			requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusInternalServerError, "INTERNAL", "the upgrade whose fresh ask had no answer")
		})
	}
}

// A broker token's open socket whose check at its kept end U fires late closes once the server's
// clock reaches U plus one check, not one check after the late check began: a check's wait for the
// broker ends one check past the kept end however late it starts (brokerTokenStillLive). The
// server reads its clock half a check past the fake its timers run on (serverReadsAhead), as a
// real clock is read some time after the timer that woke it fell due, so its check at U begins at
// U + 0.5 s by its own reading. The broker holds that check's introspection, and the socket closes
// for a reopen (4001) with no frame once the fake reaches U + 1 s.
//
// Control: the check's wait ending one check from its own start where the kept end has passed
// leaves the socket open at U + 1 s with that wait's deadline armed for U + 1.5 s, and the row
// fails there.
func TestABrokerSocketsCheckThatFiresLateClosesItOneCheckPastItsKeptEnd(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, serverReadsAhead(check/2), brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-check-at-its-kept-end-fires-late"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, opened))
	client := rig.openLiveSocket(t, caller, token)
	socket := registeredLiveSocket(t, rig)
	kept := opened.Add(ciphertoken.AffirmativeCacheTTL)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), kept, check, client.open, "the broker token's live socket")
	started, _ := transport.hold(t)
	fake.Set(kept)
	testwait.Receive(t, "the late check's introspection to reach the held broker", started)
	deadline := kept.Add(check)
	fake.Set(deadline)
	armed := testwait.Until(t, "the socket's end at its kept end plus one check, or its check's deadline armed past it (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, ended(socket.ctx.Done()) || slices.ContainsFunc(armed, func(at time.Time) bool { return at.After(deadline) && at.Before(deadline.Add(check)) })
	})
	if !ended(socket.ctx.Done()) {
		t.Fatalf("the live socket is open at its kept end plus one check, %s, with its late check still waiting for the broker (deadlines armed: %v), want it closed there",
			deadline.Format(time.RFC3339Nano), armed)
	}
	if code, messages := client.closeCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
		t.Fatalf("the live socket whose late check had no answer closed with %d after %d frames, want %d after 0 frames", code, messages, contracts.LiveSocketMaxAgeClose)
	}
}

// A broker token's open socket whose check begins before its kept end U and finds the verifier's
// answer already gone waits for the broker until U plus one check, not one check from its own
// start: a check's wait ends one check past the kept end however the check began
// (brokerTokenStillLive). The verifier reads a clock of its own, kept half a check ahead of the
// server's, as the row of the slow broker in another request's flight does
// (TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds), so the answer the upgrade's
// verification read ends at U on it while the server's check falls at U - 0.5 s. That check
// misses the verifier's cache and asks the broker, which holds it while the server's clock moves
// to U + 0.75 s, past the check's start plus one check, and then answers that the token is live:
// the socket stays open and takes that answer's end as its kept end.
//
// Control: the check's wait ending one check from its own start whatever its kept end
// (brokerTokenStillLive asking from now) closes the socket at U + 0.5 s, and the row fails there.
func TestABrokerSocketsCheckThatMissesTheCacheBeforeItsKeptEndWaitsUntilOneCheckPastIt(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	cacheClock := &verifierClock{fake: clocktest.New(opened.Add(check / 2))}
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
		o.Now = cacheClock.now
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-check-misses-the-cache-before-its-kept-end"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, cacheClock.fake.Now()))
	client := rig.openLiveSocket(t, caller, token)
	socket := registeredLiveSocket(t, rig)
	kept := cacheClock.fake.Now().Add(ciphertoken.AffirmativeCacheTTL)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification read")
	began := kept.Add(-check / 2)
	for at := opened.Add(check); at.Before(began); at = at.Add(check) {
		awaitArmedAt(t, fake, "the socket's check that reads the kept answer", at)
		checked := rig.served.heartbeatChecks.Load()
		cacheClock.fake.Set(at.Add(check / 2))
		fake.Set(at)
		checksReturn(t, rig.served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1, nil)
	}
	awaitArmedAt(t, fake, "the socket's check half a check before its kept end", began)
	cacheClock.fake.Set(kept)
	started, release := transport.hold(t)
	fake.Set(began)
	testwait.Receive(t, "the check's introspection to reach the held broker", started)
	answered, deadline := kept.Add(check*3/4), kept.Add(check)
	fake.Set(answered)
	armed := testwait.Until(t, "the check's deadline armed for its kept end plus one check, or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, ended(socket.ctx.Done()) || slices.ContainsFunc(armed, deadline.Equal)
	})
	if ended(socket.ctx.Done()) {
		t.Fatalf("the live socket closed (%v) at %s with its check, begun at %s, still waiting for the broker (deadlines armed: %v), want it open until its kept end plus one check, %s",
			context.Cause(socket.ctx), answered.Format(time.RFC3339Nano), began.Format(time.RFC3339Nano), armed, deadline.Format(time.RFC3339Nano))
	}
	release()
	awaitSocketKeptEnd(t, socket, kept.Add(ciphertoken.AffirmativeCacheTTL), "the check to take the broker's answer before its kept end plus one check")
	if ended(socket.ctx.Done()) {
		t.Fatalf("the live socket closed (%v) once the broker answered its check before its kept end plus one check, want it open", context.Cause(socket.ctx))
	}
	if !client.open() {
		t.Fatalf("the page's live socket closed once the broker answered its check before its kept end plus one check: %v", client.err)
	}
}
