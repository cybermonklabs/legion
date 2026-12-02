package api

// The state table of revocation on a socket (R2 of dispatch://INFRA-7327/spec, "Revocation on a
// socket"): a socket resolves its credential again every CredentialCheck, one second, apart from
// the live socket's fifteen-second StreamHeartbeat, and the check reads the process's identity
// cache and a broker token's kept answer, so a revocation committed on one process closes the
// sockets it opened on another at the first check after the other's entry ends. The table's rows
// run on two processes over one database, A and B, each a pool of its own, the revocation through
// A and the socket on B, with fake clocks for B's cache and its checks; the rest of the file holds
// the live socket's own part, which writes no frame and takes no subscribe once its context ends.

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
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkPerson is the person every cookie row of the state table signs in.
const checkPerson = "a.person@d.example"

// sessionRead is the text of the statement a cookie's read of its session generation sends
// (store.PgSessionStore.CurrentSessionGeneration), which a row counts by its login.
const sessionRead = "from user_sessions where login"

// tokenRead is the text of the statement a personal token's lookup sends (lookUpPersonalToken),
// which a row counts by the token's SHA-256.
const tokenRead = "where token_hash"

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
// a sign-in issuer: a pool of its own on the pair's database (storetest.TracedStore, the second
// process's pool storetest.SecondProcess opens, traced), whose statements counter sees; a cookie
// identity confirming membership with endedIssuer; and one identity cache on the process's fake
// clock that the identity, its membership and the API share, read through reads. Its sockets
// resolve their caller every check on that fake (Deps.CredentialCheck, Deps.Clock), and their
// pings and read deadlines run on fakes no one moves, so no ping goes out and no pong the runner
// holds back ends a socket: the checks a row moves through are the fake's alone.
type checkProcess struct {
	database  *store.Store
	counter   *statementCounter
	sessions  *store.PgSessionStore
	people    *store.PgPeopleStore
	cache     *identity.Cache
	clock     *clocktest.Fake
	reads     *verifierClock
	documents *docs.Service
	handler   http.Handler
	server    *httptest.Server
	sockets   *servedSockets
}

func newCheckProcess(t *testing.T, database *store.Store, check time.Duration) *checkProcess {
	t.Helper()
	counter := &statementCounter{}
	traced := storetest.TracedStore(t, database, counter)
	fake := clocktest.New(time.Now())
	reads := &verifierClock{fake: fake}
	cache := identity.NewCache(cacheClock{Fake: fake, reads: reads})
	sessions := store.NewPgSessionStore(traced.Pool)
	people := store.NewPgPeopleStore(traced.Pool, testSigningKey, nil)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Cache: cache, Membership: &identity.Membership{
		People: people, Sessions: sessions, SignIn: endedIssuer{}, Rule: identity.GroupRule{Group: "dispatch-members"}, Cache: cache,
	}}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: traced, Events: broker, Identity: person, Settle: time.Hour})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	deps, err := NewDeps(DepsInput{
		Store: traced, Identity: person, IdentityCache: cache, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(mux.ServeHTTP))
	t.Cleanup(server.Close)
	return &checkProcess{
		database: traced, counter: counter, sessions: sessions, people: people, cache: cache, clock: fake, reads: reads,
		documents: documents, handler: mux, server: server, sockets: sockets,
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
	return openLiveSocketAt(t, gws.DefaultDialer, p.wsURL("/ws/live"), credential).read()
}

// openDocument opens the document socket of artifactID on the process with credential, as the
// dashboard's editor does, and closes it when the test ends.
func (p *checkProcess) openDocument(t *testing.T, artifactID string, credential http.Header) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{wsURL: p.wsURL("/ws/doc/" + artifactID), sockets: p.sockets, headers: credential, artifactID: artifactID, doc: crdt.New()}
	peer.connect(t)
	t.Cleanup(peer.close)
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

func newCheckPair(t *testing.T, check time.Duration) *checkPair {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if err := store.NewPgPeopleStore(database.Pool, testSigningKey, nil).SignIn(ctx, checkPerson, "refresh-token"); err != nil {
		t.Fatalf("record the sign-in: %v", err)
	}
	generation, err := store.NewPgSessionStore(database.Pool).EnsureSession(ctx, checkPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(checkPerson, generation, testSigningKey, false))
	if err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return &checkPair{
		a: newCheckProcess(t, database, check), b: newCheckProcess(t, database, check), database: database,
		cookie: http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}},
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
// it from first up to next, not including next, each once the socket has armed it
// (driveHeartbeats), and waits at each for that check's read of reads, the clock the check reads
// first while the entry it resolves from stands: a check that skipped a beat, or one on a clock of
// its own, never makes the read. The socket is open at each move, or the check before it would
// have armed no more.
func socketChecksResolve(t *testing.T, fake *clocktest.Fake, reads *verifierClock, first, next time.Time, check time.Duration) {
	t.Helper()
	for at := first; at.Before(next); at = at.Add(check) {
		before := reads.reads.Load()
		driveHeartbeats(t, fake, at, 1, check, 1)
		waitUntil(t, fmt.Sprintf("the check at %s to read its caller's entry", at.Format(time.RFC3339Nano)), func() bool {
			return reads.reads.Load() > before
		})
	}
}

// socketClosesAtNext moves fake to next, the first check at or past the end of the entry that held
// the socket's caller, holding that check's first read of reads until the row has seen the check
// after it armed, which the server arms as it takes next and takes only once the check before next
// has returned with the caller still resolving: the socket is open then, so no check before next
// closed it. It then lets the read go; the caller reads the close that check makes, and a product
// that waits on the server's clock before it closes a refused socket leaves it open there.
func socketClosesAtNext(t *testing.T, fake *clocktest.Fake, reads *verifierClock, next time.Time, check time.Duration, open func() bool, what string) {
	t.Helper()
	awaitArmedAt(t, fake, "the check of "+what+" at its entry's end", next)
	release := reads.hold(t, next)
	fake.Set(next)
	after := next.Add(check)
	armed := testwait.Until(t, "the check after the one at the end of "+what+"'s entry armed for "+after.Format(time.RFC3339Nano)+", or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, !open() || slices.ContainsFunc(armed, after.Equal)
	})
	if !open() {
		t.Fatalf("%s ended before the check at the end of its caller's entry (deadlines armed: %v): an earlier check closed it", what, armed)
	}
	release()
}

// checksWhileOpen moves fake through n checks of the one socket open from first, each one check
// after the one before and only once the socket has armed it, and answers the check after them
// once it is armed: each check seen armed says every check two or more before it found the caller
// still resolving. It fails at once when the socket ends instead, naming the check it ended at.
// Where reads is not nil, the clock each check reads first, it waits after each move for that
// check's read, so no check reads its first moment past the next one's; a check's later reads may
// still read the next check's moment, as the row cannot tell when a check has returned before the
// one after it is taken (see keptAnswers).
func checksWhileOpen(t *testing.T, fake *clocktest.Fake, reads *verifierClock, first time.Time, n int, check time.Duration, open func() bool, what string) time.Time {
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
			return at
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
	return at
}

// keptAnswers is the bound on how many times n checks of one credential, from the open, read it
// again, each read starting an entry or a kept answer that stands entry. A check's reads land on
// its own moment or the next one's (checksWhileOpen), so the read that finds an entry ended comes
// at its end or one check after, and the entry it keeps starts there or one check later still:
// entries stand entry to entry and two checks. The upgrade's entry starts at the open, so the
// first read again is at its end or one check after. Most is the count where every entry stands
// entry, least where every one stands two checks more. A check that read the credential each
// time, or an entry that stood longer, falls outside.
func keptAnswers(n int, entry, check time.Duration) (least, most int) {
	checks := int(entry / check)
	return (n-checks)/(checks+2) + 1, (n + 1) / checks
}

// requireKept fails when got, what n checks of one credential did, is outside keptAnswers' bound
// for entries that stand entry: once at each entry's end.
func requireKept(t *testing.T, what string, got, n int, entry time.Duration) {
	t.Helper()
	least, most := keptAnswers(n, entry, time.Second)
	if got < least || got > most {
		t.Fatalf("%s %d times, want %d to %d: once at the end of each %s entry", what, got, least, most, entry)
	}
	t.Logf("%s %d times, once at the end of each %s entry (%d to %d)", what, got, entry, least, most)
}

// ended reports whether ended has closed.
func ended(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// R2's state table, rows 1 to 10 of Task 4's plan: a revocation committed on A closes the socket B
// holds for the credential at the first check after B's entry for it ends, at most the entry's 5
// seconds and one check on B's clock, and a request on B is refused after it; while the credential
// stands, B's checks read its entry and no statement; and a check of 15 seconds leaves the socket
// open 10 seconds after the revocation. B's checks and its cache run on one fake the row moves a
// check at a time: each check short of the entry's end finds the entry (socketChecksResolve), and
// the close is the check's at that end (socketClosesAtNext). A read-only token opens no live
// socket (403 READ_ONLY_TOKEN, refuseLimitedToken), so its row is its requests on B.
func TestARevokedCredentialClosesItsSocketAtTheNextCheckAfterItsEntryEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second
	bound := identity.IdentityCacheTTL + check

	// liveRow is a row whose credential opens a live socket on B and is revoked through A.
	liveRow := func(t *testing.T, credential func(*checkPair) http.Header, revoke func(*testing.T, *checkPair), entry time.Duration, refusedCode string) {
		t.Helper()
		pair := newCheckPair(t, check)
		presented := credential(pair)
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, presented)
		revoke(t, pair)
		// The revocation committed with B's clock standing at the open: the row's bound is read
		// from that moment.
		next := opened.Add(entry)
		socketChecksResolve(t, pair.b.clock, pair.b.reads, opened.Add(check), next, check)
		socketClosesAtNext(t, pair.b.clock, pair.b.reads, next, check, client.open, "the live socket")
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the live socket closed with %d %q at the first check after its caller's entry ended, want 1008", closed.Code, closed.Text)
		}
		if took := next.Sub(opened); took > bound {
			t.Fatalf("the live socket closed %s on B's clock after the revocation, want at most %s", took, bound)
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
		socketChecksResolve(t, pair.b.clock, pair.b.reads, opened.Add(check), next, check)
		socketClosesAtNext(t, pair.b.clock, pair.b.reads, next, check, func() bool { return !ended(peer.connection().Ended) }, "the document socket")
		testwait.Receive(t, "the document socket's close at the first check after its cookie's entry ended", peer.connection().Ended)
		if took := next.Sub(opened); took > bound {
			t.Fatalf("the document socket closed %s on B's clock after the sign-in ended, want at most %s", took, bound)
		}
		// The room goes on without the peer: an edit after the close reaches the room and not it.
		if _, err := replaceDocumentText(pair.b.database, pair.b.documents, artifactID, "written after the close", model.Actor{Kind: "user", ID: "another@d.example"}); err != nil {
			t.Fatalf("edit the document after the close: %v", err)
		}
		peer.assertTextLacks(t, "written after the close")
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
		liveRow(t, cookie, signOut, identity.IdentityCacheTTL, "")
	})
	t.Run("2 a sign-out closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, signOut)
	})
	t.Run("3 a sign-in Membership ends closes the cookie's live socket", func(t *testing.T) {
		t.Parallel()
		liveRow(t, cookie, membershipEnds, identity.IdentityCacheTTL, "")
	})
	t.Run("4 a sign-in Membership ends closes the cookie's document socket", func(t *testing.T) {
		t.Parallel()
		documentRow(t, membershipEnds)
	})
	t.Run("5 a revoke closes a writing personal token's live socket", func(t *testing.T) {
		t.Parallel()
		var id string
		liveRow(t, func(pair *checkPair) http.Header {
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
		if response == nil || response.StatusCode != http.StatusForbidden {
			t.Fatalf("a read-only token's upgrade on B: %v (%v), want 403 READ_ONLY_TOKEN", err, response)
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
		// The token expires four seconds after the database's now at its mint, so B's entry for it
		// is cut to what the database says is left, less than its five seconds, and the first
		// check at or past it is the fourth. That check reads the token once the database's own
		// clock has passed the expiry, which is what a refusal of it reads.
		const life = 4 * time.Second
		var expiry time.Time
		liveRow(t, func(pair *checkPair) http.Header {
			var now time.Time
			if err := pair.database.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
				t.Fatalf("read the database's now: %v", err)
			}
			expiry = now.Add(life)
			_, secret := pair.mint(t, map[string]any{"name": "the expiring token", "scopes": []string{model.ScopePerson}, "expires_at": expiry.Format(time.RFC3339Nano)})
			return withBearer(secret)
		}, func(t *testing.T, pair *checkPair) {
			testwait.Until(t, "the database's clock to pass the token's expiry "+expiry.Format(time.RFC3339Nano), func() (time.Time, bool) {
				var now time.Time
				if err := pair.database.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
					t.Fatalf("read the database's now: %v", err)
				}
				return now, now.After(expiry)
			})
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
		socketChecksResolve(t, fake, rig.verifierClock, opened.Add(check), next, check)
		socketClosesAtNext(t, fake, rig.verifierClock, next, check, client.open, "the broker token's live socket")
		if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
			t.Fatalf("the broker token's live socket closed with %d %q, want 1008", closed.Code, closed.Text)
		}
		if took := next.Sub(opened); took > hold+check {
			t.Fatalf("the broker token's live socket closed %s after the broker stopped holding it live, want at most the verifier's hold %s and one check", took, hold)
		}
		response := httptest.NewRecorder()
		rig.api.ServeHTTP(response, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil))
		if response.Code != http.StatusUnauthorized || responseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("a request after the close: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, response.Body.String())
		}
	})
	t.Run("9 a cookie's live socket stays open across 20 checks reading its entry", func(t *testing.T) {
		t.Parallel()
		pair := newCheckPair(t, check)
		opened := pair.b.clock.Now()
		client := pair.b.openLive(t, pair.cookie)
		since := pair.b.counter.mark()
		checksWhileOpen(t, pair.b.clock, pair.b.reads, opened.Add(check), 21, check, client.open, "the cookie's live socket")
		// The 21st check's being taken says the first 20 returned; each entry stands five checks
		// from the read that kept it, so 20 checks read the session once at each entry's end
		// (keptAnswers) and at no other.
		requireKept(t, "20 checks of the cookie's live socket read its session", pair.b.counter.count(since, sessionRead, checkPerson), 20, identity.IdentityCacheTTL)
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
		requireKept(t, "20 checks of the personal token's live socket looked the token up", pair.b.counter.count(since, tokenRead, fmt.Sprint(hash[:])), 20, identity.IdentityCacheTTL)
		client.sentNothingUnread(t, "the personal token's live socket across its checks")
	})
	t.Run("9b a broker token's live socket stays open across 20 checks reading its kept answer", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		// One introspection in the address's bucket and none back for an hour on the verifier's
		// clock, so a check that took from it would show.
		rig := newDocumentSocketTokenRig(t, check, fake, func(options *ciphertoken.Options) {
			options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		})
		caller := newBrokerCaller(t)
		const token = "a-token-the-broker-holds-live"
		rig.broker.Says(token, liveNamedToken(caller.jkt))
		client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live",
			presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/live", token, nil))).read()
		asked := rig.broker.Count()
		checksWhileOpen(t, fake, rig.verifierClock, opened.Add(check), 21, check, client.open, "the broker token's live socket")
		requireKept(t, "20 checks of the broker token's live socket asked the broker", int(rig.broker.Count()-asked), 20, ciphertoken.AffirmativeCacheTTL)
		client.sentNothingUnread(t, "the broker token's live socket across its checks")
		// The bucket is where the upgrade left it, its one introspection: a stranger at the
		// socket's address is asked about once and refused the next.
		stranger := strangerAtTheSocketsAddress(t, rig)
		if response := stranger("a-token-the-broker-never-issued-1"); response.Code != http.StatusUnauthorized || responseCode(t, response) != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("a stranger's first token at the socket's address after the checks: status=%d body=%s, want 401 BROKER_TOKEN_NOT_ACTIVE, the bucket's one introspection", response.Code, response.Body.String())
		}
		if response := stranger("a-token-the-broker-never-issued-2"); response.Code != http.StatusTooManyRequests {
			t.Fatalf("a stranger's second token at the socket's address: status=%d body=%s, want 429, the bucket spent", response.Code, response.Body.String())
		}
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
// nothing of the source address's bucket, never Live, which spends one introspection at each kept
// answer's end: a stranger who empties an address's bucket must not close every socket opened
// from it. A live answer gives back what it took, so only an empty bucket tells the two apart: the
// stranger empties it after the upgrade, with one token the broker never issued (asked about, and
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
	rig := newDocumentSocketTokenRig(t, check, fake, func(options *ciphertoken.Options) {
		options.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
	})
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
	asked := rig.broker.Count()
	checksWhileOpen(t, fake, rig.verifierClock, opened.Add(check), 101, check, client.open, "the broker token's live socket beside an empty bucket")
	requireKept(t, "100 checks asked the broker", int(rig.broker.Count()-asked), 100, ciphertoken.AffirmativeCacheTTL)
	if response := stranger("a-stranger's-token-3"); response.Code != http.StatusTooManyRequests {
		t.Fatalf("the stranger's third token after 100 checks: status=%d body=%s, want 429: the checks took nothing from the bucket and gave nothing back", response.Code, response.Body.String())
	}
}

// The live socket's ping and heartbeat frame keep StreamHeartbeat's fifteen seconds beside the
// check's one second: a server built with neither set checks its sockets every second and pings
// them every fifteen. The checks run on the server's clock and the pings on a fake of their own;
// fifteen checks move the server's clock fifteen seconds with the socket's first ping still armed
// at fifteen seconds on its own clock and no frame sent, and the ping clock's move there sends the
// heartbeat frame.
func TestTheStreamHeartbeatStaysFifteenSecondsBesideAOneSecondCheck(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	checks, pings := clocktest.New(start), clocktest.New(start)
	rig := newLiveSocketRig(t, testServerOptions{clock: checks, liveSocketClock: clocktest.Held(), liveSocketPingClock: pings}, nil)
	if heartbeat, check := rig.served.deps.StreamHeartbeat, rig.served.deps.CredentialCheck; heartbeat != 15*time.Second || check != time.Second {
		t.Fatalf("a server built with neither set has StreamHeartbeat %s and CredentialCheck %s, want 15s and 1s", heartbeat, check)
	}
	client := rig.dial(t, asUser("alice"))
	firstPing := start.Add(15 * time.Second)
	pings.AwaitArmedAt(t, "the socket's first ping", firstPing)
	checksWhileOpen(t, checks, nil, start.Add(time.Second), 15, time.Second, client.open, "the socket")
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
	t.Cleanup(func() { close(hold.done) })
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
	client := rig.open(t, gws.DefaultDialer, nil)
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
	next := rig.fake.Now().Add(time.Second)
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
			next := rig.pings.Now().Add(rig.served.deps.StreamHeartbeat)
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
