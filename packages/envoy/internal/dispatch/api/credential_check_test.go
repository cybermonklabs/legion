package api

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
	"runtime"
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
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const checkPerson = "a.person@d.example"

const tokenRead = "from agent_tokens"

type endedIssuer struct{}

func (endedIssuer) Refresh(context.Context, string) (oidc.Session, error) {
	return oidc.Session{}, oidc.ErrGrantRefused
}

type cacheClock struct {
	*clocktest.Fake
	reads *verifierClock
}

func (c cacheClock) Now() time.Time { return c.reads.now() }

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
	served    *server
}

func newCheckProcess(t *testing.T, database *store.Store, check time.Duration) *checkProcess {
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
	documents := docs.New(docs.Deps{Store: traced, Dedicated: storetest.Dedicated(t, traced.Pool), Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{
		Store: traced, Listen: storetest.ListenerPool(t, traced.Pool), Identity: person, IdentityCache: cache, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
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

func (p *checkProcess) wsURL(path string) string {
	return "ws" + strings.TrimPrefix(p.server.URL, "http") + path
}

func (p *checkProcess) openLive(t *testing.T, credential http.Header) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, p.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), credential).read()
}

func (p *checkProcess) openDocument(t *testing.T, artifactID string, credential http.Header) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{wsURL: p.wsURL("/ws/doc/" + artifactID), sockets: p.sockets, headers: credential, artifactID: artifactID, doc: crdt.New()}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	return peer
}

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
	return &checkPair{
		a: newCheckProcess(t, database, check), b: newCheckProcess(t, database, check), database: database,
		cookie: seedCheckCookie(t, database),
	}
}

func (p *checkPair) mint(t *testing.T, body map[string]any) (id, secret string) {
	t.Helper()
	response := p.a.serve(t, http.MethodPost, "/api/v1/me/agent-tokens", body, p.cookie)
	if response.Code != http.StatusCreated {
		t.Fatalf("mint a token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	minted := decodeBody[agentTokenResponse](t, response)
	return minted.ID, minted.Token
}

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

func socketChecksResolve(t *testing.T, served *server, reads *verifierClock, first, next time.Time, check time.Duration) {
	t.Helper()
	for at := first; at.Before(next); {
		before := reads.reads.Load()
		moved := at
		at = checkedThrough(t, served, reads.fake, at, 1, check, 1)
		waitUntil(t, fmt.Sprintf("the check at %s to read its caller's entry", moved.Format(time.RFC3339Nano)), func() bool {
			return reads.reads.Load() > before
		})
	}
}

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

func checksWhileOpen(t *testing.T, fake *clocktest.Fake, reads *verifierClock, first time.Time, n int, check time.Duration, open func() bool, what string) {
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
		var before int64
		if reads != nil {
			before = reads.reads.Load()
		}
		fake.Set(at)
		if reads != nil {
			waitUntil(t, fmt.Sprintf("%s: the check at %s to read its caller's entry", what, at.Format(time.RFC3339Nano)), func() bool {
				return reads.reads.Load() > before
			})
		}
		at = at.Add(check)
	}
}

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

func awaitSocketKeptEnd(t *testing.T, socket *liveSocket, until time.Time, what string) {
	t.Helper()
	kept, ok := socket.ctx.Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	if !ok {
		t.Fatalf("%s: the socket's context carries no brokerSocketKept", what)
	}
	waitUntil(t, what, func() bool { return ended(socket.ctx.Done()) || kept.get().Equal(until) })
}

func keptAnswers(n int, entry, check time.Duration) (least, most int) {
	checks := int(entry / check)
	return (n-checks)/(checks+2) + 1, (n + 1) / checks
}

func requireKept(t *testing.T, what string, got, n int, entry, check time.Duration) {
	t.Helper()
	least, most := keptAnswers(n, entry, check)
	if got < least || got > most {
		t.Fatalf("%s %d times, want %d to %d: once at the end of each %s entry", what, got, least, most, entry)
	}
	t.Logf("%s %d times, once at the end of each %s entry (%d to %d)", what, got, entry, least, most)
}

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
// user_sessions, is held under an ACCESS EXCLUSIVE lock. Once that read waits on the lock, B's
// clock moves to the check CredentialCheck after the request came, and ten of B's bounds on a
// check (socketCheckBound, short here) pass on the real clock with the upgrade unanswered. The
// lock then goes, the upgrade is answered 101, the socket's first check is armed CredentialCheck
// after its resolution, and the socket stays open through it.
//
// Control: the live socket mounted without awaitLiveUpgrade arms its first check at the request's
// arrival; that check joins the held read, passes its bound and cancels the upgrade, which then
// answers while the lock still holds its read, and the row fails there.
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
	type dialAnswer struct {
		conn *gws.Conn
		err  error
	}
	dialed := make(chan dialAnswer, 1)
	go func() {
		conn, _, err := gws.DefaultDialer.DialContext(t.Context(), pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev"), pair.cookie)
		dialed <- dialAnswer{conn: conn, err: err}
	}()
	waitUntil(t, "the upgrade's read of the sign-in to wait on the lock", func() bool { return lockWaiters(t, pair.database) > 0 })
	pair.b.clock.Set(arrived.Add(check))
	select {
	case got := <-dialed:
		t.Fatalf("the upgrade answered (%v) while its read of the sign-in still waited on the lock: a check cancelled the upgrade it was there to keep", got.err)
	case <-time.After(10 * bound):
	}
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
	got := testwait.Receive(t, "the upgrade's answer once its read of the sign-in went on", dialed)
	if got.err != nil {
		t.Fatalf("the live socket whose upgrade's read outlasted a check and its bound was refused: %v, want 101", got.err)
	}
	testcleanup.Add(t, func() { _ = got.conn.Close() })
	client := (&socketClient{conn: got.conn, frames: make(chan []byte, 4096), ended: make(chan struct{})}).read()
	checkedThrough(t, pair.b.served, pair.b.clock, arrived.Add(2*check), 1, check, 1)
	if !client.open() {
		t.Fatalf("the live socket closed at its first check after its upgrade resolved: %v", client.err)
	}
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

	liveRow := func(t *testing.T, pair *checkPair, credential func(*checkPair) http.Header, revoke func(*testing.T, *checkPair), entry time.Duration, refusedCode string) {
		t.Helper()
		presented := credential(pair)
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, presented)
		revoke(t, pair)
		next := opened.Add(entry)
		socketChecksResolve(t, pair.b.served, pair.b.reads, opened.Add(check), next, check)
		socketClosesAtNext(t, pair.b.reads, next, check, client.open, "the live socket")
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at the first check after its caller's entry ended, want 1008", closed.Code, closed.Text)
		}
		response := pair.b.serve(t, http.MethodGet, "/api/v1/whoami", nil, presented)
		if response.Code != http.StatusUnauthorized || (refusedCode != "" && responseCode(t, response) != refusedCode) {
			t.Fatalf("a request on B after the close: status=%d body=%s, want 401 %s", response.Code, response.Body.String(), refusedCode)
		}
	}
	documentRow := func(t *testing.T, end func(*testing.T, *checkPair)) {
		t.Helper()
		pair := newCheckPair(t, check)
		artifactID := pair.createSpec(t)
		opened := pair.b.clock.Now()
		peer := pair.b.openDocument(t, artifactID, pair.cookie)
		end(t, pair)
		next := opened.Add(identity.IdentityCacheTTL)
		socketChecksResolve(t, pair.b.served, pair.b.reads, opened.Add(check), next, check)
		socketClosesAtNext(t, pair.b.reads, next, check, func() bool { return !ended(peer.connection().Ended) }, "the document socket")
		testwait.Receive(t, "the document socket's close at the first check after its cookie's entry ended", peer.connection().Ended)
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
		const life = 4 * time.Second
		database := storetest.Open(t)
		at := databaseNow(t, database.Pool).Add(time.Minute)
		pair := &checkPair{
			a: newCheckProcess(t, database, check), b: newCheckProcess(t, databaseClockAt(t, database, at), check),
			database: database, cookie: seedCheckCookie(t, database),
		}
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
		hold := ciphertoken.AffirmativeCacheTTL
		next := opened.Add(hold)
		socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), next, check)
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
		checksWhileOpen(t, process.clock, process.reads, opened.Add(check), 21, check, client.open, "the cookie's live socket")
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
		checksWhileOpen(t, pair.b.clock, pair.b.reads, opened.Add(check), 21, check, client.open, "the personal token's live socket")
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

func socketCheckWaitsOnAFlight() bool {
	buffer := make([]byte, 1<<22)
	for stack := range strings.SplitSeq(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
		header, _, _ := strings.Cut(stack, "\n")
		if strings.Contains(header, "[select") &&
			strings.Contains(stack, "ciphertoken.(*Verifier).LiveKeptUntil(") &&
			strings.Contains(stack, "api.(*server).callerStillResolves(") {
			return true
		}
	}
	return false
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
func TestASocketCheckJoinedToARateLimitedRequestGetsTheBrokersAnswer(t *testing.T) {
	// Not parallel: the row reads every goroutine of the process (socketCheckWaitsOnAFlight), and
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
	checksWhileOpen(t, checks, nil, start.Add(check), 15, check, client.open, "the socket")
	client.sentNothingUnread(t, "the socket across fifteen checks inside its first heartbeat")
	if armed := pings.Armed(); !slices.ContainsFunc(armed, firstPing.Equal) {
		t.Fatalf("after fifteen checks the ping clock holds %v, want the first ping still armed at %s", armed, firstPing)
	}
	pings.Set(firstPing)
	if data := client.take(t, "the heartbeat at fifteen seconds"); string(data) != `{"type":"heartbeat"}` {
		t.Fatalf("the socket's first frame = %s, want its heartbeat", data)
	}
}

type pickState int

const (
	pickIdle pickState = iota
	pickTaken
)

type pickHold struct {
	armed  atomic.Bool
	held   chan pickState
	resume chan struct{}
	done   chan struct{}
}

func newPickHold(t *testing.T) *pickHold {
	hold := &pickHold{held: make(chan pickState), resume: make(chan struct{}), done: make(chan struct{})}
	testcleanup.Add(t, func() { close(hold.done) })
	return hold
}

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

func (h *pickHold) waitHeld(t *testing.T) pickState {
	t.Helper()
	return testwait.Receive(t, "the writer held at its pick", h.held)
}

func (h *pickHold) release() { h.resume <- struct{}{} }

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

type slowIntrospectTransport struct {
	mu      sync.Mutex
	holding bool
	started chan struct{}
	release chan struct{}
	failErr error
}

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

type heldUpgrade struct {
	answered chan struct{}
	conn     *gws.Conn
	response *http.Response
	err      error
}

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
		socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), keptEnd, check)
		started, release := transport.hold(t)
		awaitArmedAt(t, fake, "the check at the kept answer's end", keptEnd)
		fake.Set(keptEnd)
		testwait.Receive(t, "the broker introspection to enter the slow broker stand-in", started)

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

		started, release := transport.hold(t)
		cacheClock.fake.Set(keptEnd)
		whoamiDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			rec := httptest.NewRecorder()
			rig.api.ServeHTTP(rec, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
			whoamiDone <- rec
		}()
		testwait.Receive(t, "the other request's introspection to enter the slow broker stand-in", started)

		awaitArmedAt(t, fake, "the socket's check at keptEnd", keptEnd)
		beforeReads := cacheClock.reads.Load()
		fake.Set(keptEnd)
		waitUntil(t, "the socket's check at keptEnd to miss the cache and join the flight", func() bool {
			return cacheClock.reads.Load() > beforeReads
		})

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

		socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), keptEnd, check)
		rig.broker.Says(token, ciphertoken.Introspection{Active: false})
		started, release := transport.hold(t)
		awaitArmedAt(t, fake, "the check at the kept answer's end", keptEnd)
		fake.Set(keptEnd)
		testwait.Receive(t, "the introspection to reach the broker stand-in", started)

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

		socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), keptEnd, check)
		started, release := transport.hold(t)
		awaitArmedAt(t, fake, "the check at the kept answer's end", keptEnd)
		fake.Set(keptEnd)
		testwait.Receive(t, "the first renewal introspection to reach the broker stand-in", started)

		renewedAt := keptEnd.Add(500 * time.Millisecond)
		nextKeptEnd := renewedAt.Add(ciphertoken.AffirmativeCacheTTL)
		fake.Set(renewedAt)
		release()
		awaitSocketKeptEnd(t, socket, nextKeptEnd, "the renewed live answer to reach the socket's check")
		if !socket.Send(liveRefusal("still-open", "INVALID_FRAME", "after live renewal")) {
			t.Fatal("the socket closed after a live answer arrived inside the second")
		}
		client.refusal(t, "still-open", "INVALID_FRAME")

		lastHit := keptEnd.Add(5 * check)
		socketChecksResolve(t, rig.served, rig.verifierClock, keptEnd.Add(check), lastHit, check)
		awaitArmedAt(t, fake, "the last cache-hit check before the renewed kept answer ends", lastHit)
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

		socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), keptEnd, check)
		transport.failWith(io.ErrUnexpectedEOF)
		awaitArmedAt(t, fake, "the check at the kept answer's end", keptEnd)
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

		started, release := transport.hold(t)
		upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))
		testwait.Receive(t, "the upgrade's introspection to enter the slow broker stand-in", started)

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

		release()
		testwait.Receive(t, "the server's answer to the upgrade once the broker answers", upgrade.answered)
		if upgrade.err != nil {
			answer := "no response"
			if upgrade.response != nil {
				body, _ := io.ReadAll(upgrade.response.Body)
				answer = upgrade.response.Status + " " + strings.TrimSpace(string(body))
			}
			t.Fatalf("the upgrade the broker held past 2 s was answered %s (%v), want 101: no check of its socket may end it while its verification waits for the broker", answer, upgrade.err)
		}
		client := (&socketClient{conn: upgrade.conn, frames: make(chan []byte, 4096), ended: make(chan struct{})}).read()
		socket := registeredLiveSocket(t, rig)
		if !socket.Send(liveRefusal("admitted", "INVALID_FRAME", "after the held upgrade")) {
			t.Fatal("the socket admitted after the held upgrade refused a frame")
		}
		client.refusal(t, "admitted", "INVALID_FRAME")

		awaitSocketKeptEnd(t, socket, answeredAt.Add(ciphertoken.AffirmativeCacheTTL), "the kept answer the upgrade's verification left")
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
		socketChecksResolve(t, rig.served, rig.verifierClock, first, first.Add(check), check)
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
// broker and is answered 200: the check's own bound ends the check's wait alone, as the identity
// cache's joined reads outlive the request that started them (identity.Cache.JoinToken).
func TestARequestJoinedToASocketChecksIntrospectionGetsTheBrokersAnswer(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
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
	socketChecksResolve(t, rig.served, rig.verifierClock, opened.Add(check), keptEnd, check)

	started, release := transport.hold(t)
	awaitArmedAt(t, fake, "the socket's check at the kept answer's end", keptEnd)
	fake.Set(keptEnd)
	testwait.Receive(t, "the socket check's introspection to enter the slow broker stand-in", started)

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
