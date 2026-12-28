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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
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
	return newCheckProcessOn(t, database, check, http.NewServeMux())
}

type checkMux interface {
	RouteMux
	http.Handler
}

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
	return newCheckPairOn(t, database, database, check)
}

func newCheckPairOn(t *testing.T, database, b *store.Store, check time.Duration) *checkPair {
	t.Helper()
	return &checkPair{
		a: newCheckProcess(t, database, check), b: newCheckProcess(t, b, check), database: database,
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

func socketClosesAtNext(t *testing.T, reads *verifierClock, next time.Time, what string, open func() (bool, string)) {
	t.Helper()
	awaitArmedAt(t, reads.fake, "the check of "+what+" at its entry's end", next)
	release := reads.hold(t, next)
	before := reads.reads.Load()
	reads.fake.Set(next)
	at := next.Format(time.RFC3339Nano)
	testwait.Until(t, fmt.Sprintf("the check of %s at %s to read the held clock, or the socket's end", what, at), func() (int64, bool) {
		read := reads.reads.Load()
		isOpen, _ := open()
		return read, !isOpen || read > before
	})
	if isOpen, how := open(); !isOpen {
		t.Fatalf("%s ended (%s) before its check at %s read the held clock, want it open until that check: an earlier check closed it", what, how, at)
	}
	release()
}

func liveSocketOpen(client *socketClient) func() (bool, string) {
	return func() (bool, string) {
		if client.open() {
			return true, ""
		}
		return false, fmt.Sprint(client.err)
	}
}

func documentSocketOpen(peer *syncedPeer) func() (bool, string) {
	connection := peer.connection()
	return func() (bool, string) {
		if !ended(connection.Ended) {
			return true, ""
		}
		return false, fmt.Sprintf("close frame %d", connection.CloseFrame())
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
			kept = at.Add(brokerAnswerHolds())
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

func brokerAnswerHolds() time.Duration {
	return time.Duration(*liveNamedTokenAt("", time.Time{}).ValidFor) * time.Second
}
func ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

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

func TestADelayedLiveUpgradeNamesTheAdmittedScopesNotABackgroundCheck(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	id, secret := pair.mint(t, map[string]any{
		"name": "the delayed upgrade's token", "scopes": []string{model.ScopePerson, model.ScopeApprove},
	})
	lock, err := pair.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	start := pair.b.clock.Now()
	upgrade := dialHeld(t, pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"=/assets/index-held.js"), withBearer(secret))
	waitUntil(t, "the admitted upgrade to wait on the build-registry gate", func() bool { return lockWaiters(t, pair.database) > 0 })
	if response := pair.a.serve(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+id,
		map[string]any{"scopes": []string{model.ScopePerson}}, pair.cookie); response.Code != http.StatusOK {
		t.Fatalf("edit the token's scopes: %d %s", response.Code, response.Body.String())
	}
	pair.b.cache.ForgetToken(id)
	checkedThrough(t, pair.b.served, pair.b.clock, start.Add(check), 2, check, 1)
	select {
	case <-upgrade.answered:
		t.Fatal("the upgrade answered before the build-registry gate opened")
	default:
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the delayed upgrade's 101", upgrade.answered)
	if upgrade.err != nil || upgrade.response == nil || upgrade.response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("the delayed upgrade answered %v (%v), want 101", upgrade.response, upgrade.err)
	}
	testcleanup.Add(t, func() { _ = upgrade.conn.Close() })
	want := map[string]any{
		"kind": "agent", "person": checkPerson, "scopes": []any{"person", "approve"}, "sign_in_required": false,
	}
	if problem := callerheadertest.Difference(upgrade.response.Header.Values(callerheadertest.Header), want); problem != "" {
		t.Error(problem)
	}
	var admitted *liveSocket
	waitUntil(t, "the admitted socket to register", func() bool {
		all := pair.b.served.liveSockets.all()
		if len(all) != 1 {
			return false
		}
		admitted = all[0]
		return true
	})
	if !slices.Equal(admitted.caller.Credential.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
		t.Errorf("the socket was admitted under %v, want person and approve", admitted.caller.Credential.Scopes)
	}
	client := (&socketClient{conn: upgrade.conn, frames: make(chan []byte, 4096), ended: make(chan struct{})}).read()
	if response := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the admitted token: %d %s", response.Code, response.Body.String())
	}
	pair.b.cache.ForgetToken(id)
	next := pair.b.clock.Now().Add(check)
	awaitArmedAt(t, pair.b.clock, "the revoked socket's next check", next)
	pair.b.clock.Set(next)
	if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
		t.Errorf("the later revoked token closed with %d, want 1008", closed.Code)
	}
}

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
		socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, client.open, "the live socket")
		socketClosesAtNext(t, pair.b.reads, next, "the live socket", liveSocketOpen(client))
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
		open := func() bool { return !ended(peer.connection().Ended) }
		socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, open, "the document socket")
		socketClosesAtNext(t, pair.b.reads, next, "the document socket", documentSocketOpen(peer))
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
		pair := newCheckPairOn(t, database, storetest.ClockAt(t, database, at), check)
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

		hold := brokerAnswerHolds()
		next := opened.Add(hold)
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), next, check, client.open, "the broker token's live socket")
		socketClosesAtNext(t, rig.verifierClock, next, "the broker token's live socket", liveSocketOpen(client))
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
		brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(brokerAnswerHolds()), 21, check, client.open, "the broker token's live socket")
		requireKept(t, "20 checks of the broker token's live socket asked the broker", int(rig.broker.Count()-asked), 20, brokerAnswerHolds(), check)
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
	brokerChecksWhileOpen(t, fake, rig, socket, opened.Add(check), opened.Add(brokerAnswerHolds()), 101, check, client.open, "the broker token's live socket beside an empty bucket")
	requireKept(t, "100 checks asked the broker", int(rig.broker.Count()-asked), 100, brokerAnswerHolds(), check)
	if response := stranger("a-stranger's-token-3"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's third token after 100 checks: status=%d body=%s, want 429: the checks took nothing from the bucket and gave nothing back", response.Code, response.Body.String())
	}
}

func socketCheckWaitsOnAFlight() bool {
	return goroutinesParkedIn("select", "ciphertoken.(*Verifier).LiveKeptUntil(", "api.(*server).callerStillResolves(") > 0
}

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

	keptEnd := opened.Add(brokerAnswerHolds())
	for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
		awaitArmedAt(t, fake, "the socket's check that reads the kept answer", at)
		checked := rig.served.heartbeatChecks.Load()
		cacheClock.fake.Set(at)
		fake.Set(at)
		waitUntil(t, "the socket's check that reads the kept answer to return", func() bool {
			return rig.served.heartbeatChecks.Load() > checked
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
	awaitSocketKeptEnd(t, socket, keptEnd.Add(brokerAnswerHolds()), "the socket's check to take the broker's answer once the flight it joined was refused at the bucket")
	if ended(socket.ctx.Done()) {
		code, _ := client.closeCode(t)
		t.Fatalf("the socket closed with %d once the request's flight its check joined was refused at the bucket, want it open with the broker's answer", code)
	}
	if got := rig.broker.Count() - asked; got != 1 {
		t.Fatalf("the refused request and the socket's check brought the broker %d introspections, want 1: the check's own", got)
	}
}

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
	holding, started, release := tr.holding, tr.started, tr.release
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
	tr.mu.Lock()
	failErr := tr.failErr
	tr.mu.Unlock()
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

func (u *heldUpgrade) answer() string {
	if u.response == nil {
		return "no response"
	}
	body, _ := io.ReadAll(u.response.Body)
	return u.response.Status + " " + strings.TrimSpace(string(body))
}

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
		keptEnd := opened.Add(brokerAnswerHolds())
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		started, release := transport.hold(t)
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
		keptEnd := opened.Add(brokerAnswerHolds())

		for at := opened.Add(check); at.Before(keptEnd); at = at.Add(check) {
			awaitArmedAt(t, fake, "the socket's cache-hit check", at)
			checked := rig.served.heartbeatChecks.Load()
			cacheClock.fake.Set(at)
			fake.Set(at)
			waitUntil(t, "the socket's cache-hit check to return", func() bool {
				return rig.served.heartbeatChecks.Load() > checked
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
		keptEnd := opened.Add(brokerAnswerHolds())

		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		rig.broker.Says(token, ciphertoken.Introspection{Active: false})
		started, release := transport.hold(t)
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
		keptEnd := opened.Add(brokerAnswerHolds())

		socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")
		started, release := transport.hold(t)
		fake.Set(keptEnd)
		testwait.Receive(t, "the first renewal introspection to reach the broker stand-in", started)

		renewedAt := keptEnd.Add(500 * time.Millisecond)
		nextKeptEnd := keptEnd.Add(brokerAnswerHolds())
		fake.Set(renewedAt)
		release()
		awaitSocketKeptEnd(t, socket, nextKeptEnd, "the renewed live answer to reach the socket's check")
		if !socket.Send(liveRefusal("still-open", "INVALID_FRAME", "after live renewal")) {
			t.Fatal("the socket closed after a live answer arrived inside the second")
		}
		client.refusal(t, "still-open", "INVALID_FRAME")

		lastHit := nextKeptEnd.Add(-check)
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, keptEnd.Add(check), lastHit, check, client.open, "the broker token's live socket")
		beforeReads := rig.verifierClock.reads.Load()
		fake.Set(lastHit)
		waitUntil(t, "the check before the renewed kept answer's end to read the renewed cache entry", func() bool {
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
		keptEnd := opened.Add(brokerAnswerHolds())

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
			t.Fatalf("the upgrade the broker held past 2 s was answered %s (%v), want 101: no check of its socket may end it while its verification waits for the broker", upgrade.answer(), upgrade.err)
		}
		client := newSocketClient(upgrade.conn).read()
		socket := registeredLiveSocket(t, rig)
		if !socket.Send(liveRefusal("admitted", "INVALID_FRAME", "after the held upgrade")) {
			t.Fatal("the socket admitted after the held upgrade refused a frame")
		}
		client.refusal(t, "admitted", "INVALID_FRAME")

		keptEnd := opened.Add(brokerAnswerHolds())
		awaitSocketKeptEnd(t, socket, keptEnd, "the kept answer the upgrade's verification left")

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

		lastBefore := first
		for lastBefore.Add(check).Before(keptEnd) {
			lastBefore = lastBefore.Add(check)
		}
		socketChecksResolve(t, rig.served, fake, rig.verifierClock, first.Add(check), lastBefore, check, client.open, "the broker token's live socket")
		beforeReads := rig.verifierClock.reads.Load()
		fake.Set(lastBefore)
		waitUntil(t, "the check before the kept answer's end to read the kept answer", func() bool {
			return rig.verifierClock.reads.Load() > beforeReads
		})
		awaitArmedAt(t, fake, "the socket's check at its kept answer's end, between two checks", keptEnd)
	})
}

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
	keptEnd := opened.Add(brokerAnswerHolds())
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), keptEnd, check, client.open, "the broker token's live socket")

	started, release := transport.hold(t)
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

// A broker token's live socket whose check reads the verifier's kept answer before that answer's
// end U and returns after it checks once more at once: the end it took has passed when it
// returns, and the next check on the interval would find the answer gone with almost none of its
// deadline (brokerTokenStillLive: U plus CredentialCheck) left for the broker. The checks fall
// half a second off U's whole seconds: a request on the token half a second before the open
// leaves the answer the upgrade reads, kept until U, so the checks fall at U - 0.5 s and
// U + 0.5 s. The check at U - 0.5 s reads the kept answer and is held before it returns (a
// stand-in for the check that waits once brokerTokenStillLive has answered), while the fake moves
// to U. With the clock still at U, that check and one more return, the second having asked the
// broker, whose fresh answer moves the socket's kept end to U plus that answer's validity, and the
// check after is armed at U + 1 s.
//
// Control: a wake at the kept end only while that end is still to come (until.After(now)) arms
// the next check at U + 0.5 s, and the row gives up waiting for the fresh kept end.
func TestABrokerSocketWhoseKeptAnswerEndsDuringACheckIsCheckedAtOnceOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	entered, letGo := make(chan struct{}), make(chan struct{})
	var holdNext atomic.Bool
	rig.served.brokerTokenCheck = func(r *http.Request) error {
		err := rig.served.brokerTokenStillLive(r)
		if holdNext.CompareAndSwap(true, false) {
			close(entered)
			<-letGo
		}
		return err
	}
	release := sync.OnceFunc(func() { close(letGo) })
	testcleanup.Add(t, release)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-kept-answer-ends-during-a-check"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, warmed))
	warm := httptest.NewRecorder()
	rig.api.ServeHTTP(warm, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if warm.Code != http.StatusOK {
		t.Fatalf("the request that leaves the verifier's answer kept: status=%d body=%s, want 200", warm.Code, warm.Body.String())
	}
	kept := warmed.Add(brokerAnswerHolds())
	opened := warmed.Add(check / 2)
	fake.Set(opened)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade read")
	held := kept.Add(-check / 2)
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), held, check, client.open, "the broker token's live socket")

	checked, asked := rig.served.heartbeatChecks.Load(), rig.broker.Count()
	holdNext.Store(true)
	fake.Set(held)
	testwait.Receive(t, "the check half a check before the kept end to read the kept answer", entered)
	fake.Set(kept)
	release()
	awaitSocketKeptEnd(t, socket, kept.Add(brokerAnswerHolds()), "the check at the kept end to take the broker's fresh answer")
	if ended(socket.ctx.Done()) {
		t.Fatalf("the live socket ended (%v) at its kept end, want it open on the broker's fresh answer", context.Cause(socket.ctx))
	}
	checksReturnAlone(t, rig.served, "the held check and the one at the kept end to return", checked, 2)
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

// A broker token's live socket whose kept end no check refreshes checks once at that end,
// then one CredentialCheck after the server's observed start, without an immediate wake loop.
// A request warms the kept answer before the socket opens three quarters of a check before
// that end, so the initial timer differs from the kept-end wake the row awaits.
// serverReadsAhead puts the observed start a quarter check later.
// Control: an unconditional wake at a past kept end arms at that observed start, not an interval
// after it, and fails the exact timer assertion.
func TestABrokerSocketWhoseKeptEndNoCheckRefreshesIsCheckedOnceNotInASpin(t *testing.T) {
	t.Parallel()
	const check = time.Second
	const ahead = check / 4
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake, serverReadsAhead(ahead))
	var asked atomic.Int64
	rig.served.brokerTokenCheck = func(*http.Request) error {
		asked.Add(1)
		return nil
	}
	caller := newBrokerCaller(t)
	const token = "a-token-whose-kept-end-no-check-refreshes"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, warmed))
	warm := httptest.NewRecorder()
	rig.api.ServeHTTP(warm, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if warm.Code != http.StatusOK {
		t.Fatalf("the request that leaves the verifier's answer kept: status=%d body=%s, want 200", warm.Code, warm.Body.String())
	}
	kept := warmed.Add(brokerAnswerHolds())
	fake.Set(kept.Add(-3 * check / 4))
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
		presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification left")
	awaitArmedAt(t, fake, "the socket's first check at its kept end", kept)
	checkAt := func(at time.Time) time.Time {
		t.Helper()
		checked := rig.served.heartbeatChecks.Load()
		fake.Set(at)
		checksReturn(t, rig.served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1, nil)
		after := at.Add(ahead + check)
		if armed := fake.Armed(); !slices.ContainsFunc(armed, after.Equal) {
			t.Fatalf("once the socket's check at %s returned the server's clock has timers armed for %v, want one at %s: the check after it a whole check later, not at once",
				at.Format(time.RFC3339Nano), armed, after.Format(time.RFC3339Nano))
		}
		return after
	}
	before := asked.Load()
	next := checkAt(kept)
	if got := asked.Load() - before; got != 1 {
		t.Fatalf("the socket's check was asked %d times with the clock at its kept end, want once", got)
	}
	checkAt(next)
	if got := asked.Load() - before; got != 2 {
		t.Fatalf("the socket's check was asked %d times over its first two scheduled checks past the kept end, want twice: once at each", got)
	}
	if !client.open() {
		t.Fatalf("the page's live socket closed past its kept end: %v", client.err)
	}
}

func holdViewerGate(t *testing.T, database *store.Store, upgrade func() *heldUpgrade) (*heldUpgrade, func()) {
	t.Helper()
	return holdLiveUpgradeRead(t, database, "project_access", "viewer read", upgrade)
}

func holdLiveUpgradeRead(t *testing.T, database *store.Store, table, read string, upgrade func() *heldUpgrade) (*heldUpgrade, func()) {
	t.Helper()
	release := holdLock(t, database, "lock table "+table+" in access exclusive mode")
	held := upgrade()
	waitUntil(t, "the upgrade's "+read+" to wait on the lock of "+table, func() bool {
		return ended(held.answered) || lockWaiters(t, database) > 0
	})
	if ended(held.answered) {
		t.Fatalf("the upgrade was answered (%v) before its %s waited on the lock", held.err, read)
	}
	return held, release
}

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

func liveUpgradeHeld(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string) (*heldUpgrade, func()) {
	t.Helper()
	return holdViewerGate(t, rig.database, func() *heldUpgrade {
		return dialHeld(t, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil)))
	})
}

// A sign-in's live socket is checked from its caller gate's resolution on, beside the sight gate's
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

// A personal token's document upgrade is checked from its caller's resolution, beside the sight
// gate's read of the caller's viewer (documentSocketViewer), as a live upgrade is, so a token that
// expires while that read waits is refused before any 101. B's store reads its clock at at, the
// token is minted to live 4 s past it and dials B's document socket while the read waits on
// project_access, as holdViewerGate holds it; the first check is armed one check after the open,
// the token's expiry moves to at, and B's clock moves a check at a time to the end of B's entry for
// the token, which its 4 s of life end, and whose check refuses it. The upgrade is then refused 401
// TOKEN_EXPIRED, what a request with the token is answered, while the read still waits.
//
// Controls, each a planted edit: the sight gate wrapping the checks' loop (documentSocketHandler
// handing holdUntilPrivate whileCallerResolves over seenDocumentSocket), so the checks start after
// the viewer read, arms no check while the read waits, and the row gives up waiting for the first;
// documentSocketViewer answering the read's own error in place of the check's refusal answers 500
// INTERNAL.
func TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsViewerGateWaits(t *testing.T) {
	t.Parallel()
	documentUpgradeRefusedAtExpiry(t, "project_access", "viewer read")
}

// A personal token's document upgrade is checked too while its admission reads the room's
// document's project (seenDocumentSocket's roomReadBy), after the sight gate: the row holds that
// read on artifacts, which roomReadBy's artifactProject reads and neither the caller's resolution
// nor the viewer read does, and the token expires while it waits. The check at the end of B's entry
// for the token refuses it and cancels the read, and the upgrade is refused 401 TOKEN_EXPIRED before
// any 101, never the 404 of a room the caller cannot read.
//
// Control, a planted edit: seenDocumentSocket answering a room read that failed with
// RefuseHiddenDocument whatever a check found answers 404, and the row fails at its refusal, which
// shows that the read the row holds is the room read.
func TestAPersonalTokensDocumentUpgradeIsRefusedAtItsExpiryWhileItsRoomReadWaits(t *testing.T) {
	t.Parallel()
	documentUpgradeRefusedAtExpiry(t, "artifacts", "room read")
}

func documentUpgradeRefusedAtExpiry(t *testing.T, table, read string) {
	t.Helper()
	const check = time.Second
	const life = 4 * time.Second
	database := storetest.Open(t)
	at := databaseNow(t, database.Pool).Add(time.Minute)
	pair := newCheckPairOn(t, database, storetest.ClockAt(t, database, at), check)
	artifact := pair.createSpec(t)
	id, secret := pair.mint(t, map[string]any{"name": "the expiring document token", "scopes": []string{model.ScopePerson}, "expires_at": at.Add(life).Format(time.RFC3339Nano)})
	opened := pair.b.clock.Now()
	upgrade, release := holdLiveUpgradeRead(t, pair.database, table, read, func() *heldUpgrade {
		return dialHeld(t, pair.b.wsURL("/ws/doc/"+artifact+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion())), withBearer(secret))
	})
	awaitArmedAt(t, pair.b.clock, "the document upgrade's first check while its "+read+" waits", opened.Add(check))
	setTokenExpiry(t, pair.database, tokenKinds[0], id, at)
	next := opened.Add(life)
	socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, nil, "the expiring token's document upgrade")
	pair.b.clock.Set(next)
	testwait.Receive(t, "the document upgrade's answer while its "+read+" waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.b.served, upgrade, http.StatusUnauthorized, "TOKEN_EXPIRED", "the expired personal token's document upgrade")
	release()
}

// A personal token's live upgrade is checked while it waits in its read of whether its page's
// build is retired (serveLiveSocket's retiredBuild), as while its viewer gate's read waits. The
// fleet serves one dashboard build, whose entry chunk the page names, so the read reaches
// dashboard_builds, which nothing else reads or writes while the row holds it, and waits there
// (holdLiveUpgradeRead). The token is revoked through A, B's clock moves a check at a time to the
// end of B's entry for the token, whose check refuses it and cancels the read, and the upgrade is
// refused 401 TOKEN_REVOKED, what a request with the token is answered, never 101.
//
// Control: serveLiveSocket upgrading whatever ended the read, without its socketCheckEndOf case,
// answers 101, and the row fails at its refusal.
func TestAPersonalTokensLiveUpgradeIsCheckedWhileItsBuildReadWaits(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	id, secret := pair.mint(t, map[string]any{"name": "the build read's token", "scopes": []string{model.ScopePerson}})
	const entry = "/assets/index-live.js"
	publishBuild(t, pair.database, "build-live", entry)
	registerProcess(t, pair.database, "build-live", 0)
	opened := pair.b.clock.Now()
	upgrade, release := holdLiveUpgradeRead(t, pair.database, "dashboard_builds", "read of its page's build", func() *heldUpgrade {
		return dialHeld(t, pair.b.wsURL("/ws/live?"+contracts.LiveSocketWebBuildParam+"="+entry), withBearer(secret))
	})
	awaitArmedAt(t, pair.b.clock, "the upgrade's first check while its build read waits", opened.Add(check))
	if response := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.cookie); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token on A: status=%d body=%s", response.Code, response.Body.String())
	}
	next := opened.Add(identity.IdentityCacheTTL)
	socketChecksResolve(t, pair.b.served, pair.b.clock, pair.b.reads, opened.Add(check), next, check, nil, "the revoked token's live upgrade")
	pair.b.clock.Set(next)
	testwait.Receive(t, "the upgrade's answer while its build read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, pair.b.served, upgrade, http.StatusUnauthorized, "TOKEN_REVOKED", "the revoked personal token's live upgrade")
	release()
}

// A broker token's live socket is checked from its caller gate's resolution on, beside the sight
// gate's viewer read, waking at the kept end U as an open socket does, so a revoke at the broker while that read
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
	kept := opened.Add(brokerAnswerHolds())
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, opened.Add(check), kept, check, nil, "the broker token's live upgrade")
	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	fake.Set(kept)
	testwait.Receive(t, "the upgrade's answer while its viewer read waits on the lock", upgrade.answered)
	requireUpgradeRefused(t, rig.served, upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the revoked broker token's live upgrade")
	release()
}

// A broker token's check that has no answer from the broker by its deadline (the kept end U plus
// CredentialCheck, brokerTokenStillLive) while the gate's viewer read waits refuses the upgrade
// 500 INTERNAL, a fault of the server's, because no broker answer arrived before the check's
// own deadline. The bound on a check (socketCheckBound) is an hour, so only that deadline ends
// the check while the server's clock moves past it.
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
	kept := opened.Add(brokerAnswerHolds())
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
// answer until U', U plus the answer's validity; the lock then goes, the upgrade answers 101, the
// socket registers with U' as its kept end, and its check at U + 1 s finds the caller still
// resolving.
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
	kept := opened.Add(brokerAnswerHolds())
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
	awaitSocketKeptEnd(t, socket, kept.Add(brokerAnswerHolds()), "the kept end the check at U took from the broker")
	socketChecksResolve(t, rig.served, fake, rig.verifierClock, kept.Add(check), kept.Add(2*check), check, client.open, "the live socket opened beside its checks")
	if !client.open() {
		t.Fatalf("the live socket opened beside its checks closed at its next check: %v", client.err)
	}
}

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

func (s *heldProofStore) holdNext(t *testing.T) (release func()) {
	t.Helper()
	s.armed.Store(true)
	release = sync.OnceFunc(func() { close(s.release) })
	testcleanup.Add(t, release)
	return release
}

// A broker token's live upgrade whose kept answer ends while it spends its proof is checked at once,
// by the broker's fresh answer before the 101, and admitted on that answer; its socket's first check
// falls one check after the upgrade. The upgrade's verification read the answer the broker gave it,
// kept until U, which has passed by the time the proof's spend returns, so the verification asks
// the broker again before it admits the caller (ciphertoken.Verifier.VerifyHeld), however long
// before then U passed. The verifier's clock moves to U, or to two checks past it,
// while the proof store holds the upgrade's spend (upgradeAskingAfresh); the broker holds that
// second ask, and the upgrade waits for it. Answered live, the upgrade is answered 101 after one
// introspection since the spend, the socket opens with its kept end at the end of the broker's
// fresh answer, the answer's validity past the moment the spend returned, and its first check is
// armed one check after that moment.
//
// Control: the verification admitting the answer that ended during the spend without asking again
// (VerifyHeld and Recheck taking that answer's check as passed) answers both upgrades 101. The
// first subtest fails at its wait for the park, while the broker holds the socket's first check;
// the second, whose first check has no time left before its deadline to ask the broker, gives up
// waiting for the ask.
func TestABrokerSocketWhoseKeptAnswerEndsDuringItsUpgradesSpendIsCheckedAtOnce(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, row := range []struct {
		name string
		past time.Duration
	}{
		{"the kept answer ends as the spend returns", 0},
		{"the kept answer ended two checks before the spend returns", 2 * check},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, false, row.past)
			asked := held.rig.broker.Count()
			held.answer()
			testwait.Receive(t, "the upgrade's answer once the broker answered its second ask", held.upgrade.answered)
			if held.upgrade.err != nil {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered %s (%v), want 101", row.past, held.upgrade.answer(), held.upgrade.err)
			}
			if got := held.rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade whose kept answer ended %s before its spend returned was answered 101 after %d introspections since the spend, want 1: the broker's fresh answer before the 101", row.past, got)
			}
			client := newSocketClient(held.upgrade.conn).read()
			socket := registeredLiveSocket(t, held.rig)
			kept, ok := socket.ctx.Value(brokerSocketKeptKey{}).(*brokerSocketKept)
			if !ok {
				t.Fatal("the live socket's context carries no brokerSocketKept")
			}
			if got, fresh := kept.get(), held.resolved.Add(brokerAnswerHolds()); !got.Equal(fresh) {
				t.Fatalf("the live socket opened with its kept end at %s, want %s, the end of the broker's fresh answer at the upgrade", got.Format(time.RFC3339Nano), fresh.Format(time.RFC3339Nano))
			}
			awaitArmedAt(t, held.fake, "the socket's first check, one check after the upgrade", held.resolved.Add(check))
			if !client.open() {
				t.Fatalf("the page's live socket closed before its first check: %v", client.err)
			}
		})
	}
}

type pastKeptEndUpgrade struct {
	rig       *documentSocketTokenRig
	fake      *clocktest.Fake
	caller    *brokerCaller
	transport *slowIntrospectTransport
	token     string
	upgrade   *heldUpgrade
	resolved  time.Time
	answer    func()
}

func upgradeAskingAfresh(t *testing.T, check time.Duration, document bool, past time.Duration) *pastKeptEndUpgrade {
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
	resolved := opened.Add(brokerAnswerHolds() + past)
	fake.Set(resolved)
	started, answer := transport.hold(t)
	releaseSpend()
	testwait.Receive(t, "an ask of the broker once the upgrade's spend returned", started)
	awaitParked(t, "the upgrade's goroutine", served, "select", "ciphertoken.(*Verifier).join", func() string {
		if ended(upgrade.answered) {
			return fmt.Sprintf("the upgrade whose kept answer ended before its spend returned was answered %s (%v) while the broker held an ask, want it held for the broker's fresh answer", upgrade.answer(), upgrade.err)
		}
		return ""
	})
	return &pastKeptEndUpgrade{rig: rig, fake: fake, caller: caller, transport: transport, token: token, upgrade: upgrade, resolved: resolved, answer: answer}
}

// A broker token's upgrade whose kept answer U ended while it spent its proof is refused 401
// BROKER_TOKEN_NOT_ACTIVE, the refusal a request with the token gets, once the broker's fresh
// answer says the token is no longer live: the verification waits for that answer before it
// admits the caller (ciphertoken.Verifier.VerifyHeld), so no 101 and no frame goes out on the
// answer that ended. Each socket's upgrade is held in that second ask (upgradeAskingAfresh), and
// the broker then answers that it no longer holds the token live, the one introspection since the
// spend.
//
// Control: the verification admitting the answer that ended during the spend without asking again
// (VerifyHeld and Recheck taking that answer's check as passed) answers both upgrades 101 while
// the broker holds the socket's first check, and both subtests fail at their wait for the park.
func TestABrokerUpgradeWhoseKeptAnswerEndedBeforeItsCallerResolvedIsRefusedOnTheBrokersRevoke(t *testing.T) {
	t.Parallel()
	const check = time.Second
	for _, socket := range []struct {
		name     string
		document bool
	}{{"the live socket", false}, {"the document socket", true}} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, socket.document, check/2)
			asked := held.rig.broker.Count()
			held.rig.broker.Says(held.token, ciphertoken.Introspection{Active: false})
			held.answer()
			testwait.Receive(t, "the upgrade's answer once the broker answered its fresh ask", held.upgrade.answered)
			if got := held.rig.broker.Count() - asked; got != 1 {
				t.Fatalf("the upgrade on a token the broker revoked sent %d introspections to the broker once its spend returned, want 1, its fresh ask", got)
			}
			requireUpgradeRefused(t, held.rig.served, held.upgrade, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "the upgrade on a token the broker revoked")
		})
	}
}

// A late broker check still ends at the kept end plus one check, not its own start plus one.
// A request warms the kept answer before the socket opens three quarters of a check before
// that end, so the initial timer differs from the kept-end wake the row awaits.
// serverReadsAhead makes the check observe a start half a second later while the broker holds its answer.
// Control: a deadline from that late start leaves the socket open at kept end plus one second,
// with its deadline armed half a second later.
func TestABrokerSocketsCheckThatFiresLateClosesItOneCheckPastItsKeptEnd(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	warmed := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := newDocumentSocketTokenRig(t, check, fake, serverReadsAhead(check/2), brokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	rig.served.socketCheckBound = time.Hour
	caller := newBrokerCaller(t)
	const token = "a-token-whose-check-at-its-kept-end-fires-late"
	rig.broker.Says(token, liveNamedTokenAt(caller.jkt, warmed))
	warm := httptest.NewRecorder()
	rig.api.ServeHTTP(warm, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
	if warm.Code != http.StatusOK {
		t.Fatalf("the request that leaves the verifier's answer kept: status=%d body=%s, want 200", warm.Code, warm.Body.String())
	}
	kept := warmed.Add(brokerAnswerHolds())
	fake.Set(kept.Add(-3 * check / 4))
	client := rig.openLiveSocket(t, caller, token)
	socket := registeredLiveSocket(t, rig)
	awaitSocketKeptEnd(t, socket, kept, "the kept end the upgrade's verification left")
	awaitArmedAt(t, fake, "the socket's first check at its kept end", kept)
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
// the socket stays open, completes one overdue follow-up, and serves the next scheduled check.
//
// Control: the check's wait ending one check from its own start whatever its kept end
// (brokerTokenStillLive asking from now) closes the socket at U + 0.5 s, and the row fails there.
// Control: omitting a successful rearm when its next time is overdue leaves only the held
// check completed, and fails the wait for its immediate follow-up.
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
	kept := cacheClock.fake.Now().Add(brokerAnswerHolds())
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
	checked := rig.served.heartbeatChecks.Load()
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
	awaitSocketKeptEnd(t, socket, kept.Add(brokerAnswerHolds()), "the check to take the broker's answer before its kept end plus one check")
	checksReturnAlone(t, rig.served, "the late successful check and its overdue follow-up to return", checked, 2)
	next := answered.Add(check)
	awaitArmedAt(t, fake, "the check after the late success and its overdue follow-up", next)
	if returned := rig.served.heartbeatChecks.Load() - checked; returned != 2 {
		t.Fatalf("%d checks returned after the late success, want that check and one overdue follow-up", returned)
	}
	checked = rig.served.heartbeatChecks.Load()
	fake.Set(next)
	checksReturnAlone(t, rig.served, "the next scheduled check after the late success to return", checked, 1)
	awaitArmedAt(t, fake, "the check after the next scheduled check", next.Add(check))
	if ended(socket.ctx.Done()) {
		t.Fatalf("the live socket closed (%v) once the broker answered its check before its kept end plus one check, want it open", context.Cause(socket.ctx))
	}
	if !client.open() {
		t.Fatalf("the page's live socket closed once the broker answered its check before its kept end plus one check: %v", client.err)
	}
}
