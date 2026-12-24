package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type documentSocketTokenRig struct {
	broker          *ciphertokentest.StubBroker
	verifier        *ciphertoken.Verifier
	database        *store.Store
	statements      *poolStatements
	tokens          *brokerTokenRig
	serviceTokens   *serviceTokenIssuer
	serviceVerifies *countedServiceVerifier
	sessions        *peoplestore.PgSessionStore
	logins          *countedLogins
	verifierClock   *verifierClock
	served          *server
	documents       *docs.Service
	cookie          *http.Cookie
	api             http.Handler
	server          *httptest.Server
	sockets         *servedSockets
	artifactID      string
}

const documentSocketPerson = "alice@d.example"

type documentSocketRigConfig struct {
	verifier          []func(*ciphertoken.Options)
	serviceAccounts   bool
	brokerTokenServer bool
}

func brokerTokenOptions(options ...func(*ciphertoken.Options)) func(*documentSocketRigConfig) {
	return func(config *documentSocketRigConfig) { config.verifier = append(config.verifier, options...) }
}

func verifyingServiceAccounts(config *documentSocketRigConfig) { config.serviceAccounts = true }

func withBrokerTokenServer(config *documentSocketRigConfig) { config.brokerTokenServer = true }

func newDocumentSocketTokenRig(t *testing.T, check time.Duration, fake *clocktest.Fake, options ...func(*documentSocketRigConfig)) *documentSocketTokenRig {
	t.Helper()
	ctx := context.Background()
	var config documentSocketRigConfig
	for _, option := range options {
		option(&config)
	}
	rig := &documentSocketTokenRig{verifierClock: &verifierClock{fake: fake}, statements: &poolStatements{}}
	var beats clock.Clock
	var verifierOptions []func(*ciphertoken.Options)
	if fake != nil {
		beats = fake
		verifierOptions = append(verifierOptions, func(options *ciphertoken.Options) { options.Now = rig.verifierClock.now })
	}
	verifierOptions = append(verifierOptions, config.verifier...)
	tracer := rig.statements
	var identityCache *identity.Cache
	if config.brokerTokenServer {
		rig.tokens = newBrokerTokenRigOn(t, testServerOptions{tracer: tracer}, verifierOptions...)
		rig.database, rig.broker, rig.verifier = rig.tokens.database, rig.tokens.broker, rig.tokens.deps.BrokerTokens
		identityCache = rig.tokens.deps.IdentityCache
	} else {
		rig.broker = ciphertokentest.NewStubBroker(t)
		rig.database = storetest.TracedStore(t, storetest.Open(t), tracer)
		rig.verifier = stubBrokerTokens(t, rig.broker, verifierOptions...)(rig.database)
	}
	var serviceVerifier ServiceTokenVerifier
	if config.serviceAccounts {
		rig.serviceTokens = newServiceTokenIssuer(t)
		rig.serviceVerifies = &countedServiceVerifier{ServiceTokenVerifier: rig.serviceTokens.verifier(t)}
		serviceVerifier = rig.serviceVerifies
	}
	rig.sessions = peoplestore.NewPgSessionStore(rig.database.Pool)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions}
	rig.logins = &countedLogins{Identity: person}
	broker := events.NewBroker()
	rig.documents = docs.New(docs.Deps{Store: rig.database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), rig.documents) })
	deps, err := NewDeps(DepsInput{
		Store: rig.database, Identity: rig.logins, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: rig.documents, Events: broker, OIDC: serviceVerifier,
		BrokerTokens: rig.verifier, CredentialCheck: check, Clock: beats, IdentityCache: identityCache,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	if config.serviceAccounts {
		deps.AccessAccounts = []ServiceSubject{{Subject: serviceTokenSubject}}
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	rig.served = register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, rig.served) })
	rig.api = mux
	rig.sockets = &servedSockets{finished: make(map[string]chan struct{})}
	rig.server = httptest.NewServer(rig.sockets.serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.server.Close)

	seedPeople(t, rig.database, documentSocketPerson)
	generation, err := rig.sessions.EnsureSession(ctx, documentSocketPerson)
	if err != nil {
		t.Fatalf("establish the session: %v", err)
	}
	if rig.cookie, err = http.ParseSetCookie(auth.IssueSessionCookie(documentSocketPerson, generation, testSigningKey, false)); err != nil {
		t.Fatalf("parse the session cookie: %v", err)
	}
	return rig
}

func (rig *documentSocketTokenRig) createSpec(t *testing.T) {
	t.Helper()
	signedIn := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		request.AddCookie(rig.cookie)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		rig.api.ServeHTTP(response, request)
		return response
	}
	if response := signedIn(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := signedIn(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Live document", "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.artifactID = decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

type countedLogins struct {
	identity.Identity
	looked, resolved, refused atomic.Int64
	ended                     atomic.Bool
	afterEnd                  atomic.Int64
}

func (c *countedLogins) Login(r *http.Request) (string, error) {
	c.looked.Add(1)
	if c.ended.Load() {
		c.afterEnd.Add(1)
	}
	email, err := c.Identity.Login(r)
	if err != nil {
		c.refused.Add(1)
	} else {
		c.resolved.Add(1)
	}
	return email, err
}

func (c *countedLogins) end() { c.ended.Store(true) }

func (c *countedLogins) returned() int64 { return c.resolved.Load() + c.refused.Load() }

func resolvedThrough(t *testing.T, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, logins *countedLogins) time.Time {
	t.Helper()
	looked, refused := logins.looked.Load(), logins.refused.Load()
	next := driveHeartbeats(t, served, fake, first, n, every, 1)
	if calls := logins.returned() - looked; calls != int64(n) {
		t.Fatalf("%d caller lookups returned for %d heartbeats, want one per heartbeat", calls, n)
	}
	if refusals := logins.refused.Load() - refused; refusals != 0 {
		t.Fatalf("%d of the lookups by the %d heartbeats the row moved through refused the socket's caller, want none: the caller has not ended", refusals, n)
	}
	return next
}

func closesAtTheNextLookup(t *testing.T, fake *clocktest.Fake, next time.Time, logins *countedLogins, what string, ended <-chan struct{}, how func() string, awaitClosed func()) {
	t.Helper()
	logins.end()
	select {
	case <-ended:
		t.Fatalf("%s ended (%s) with the server's clock at the last heartbeat before its caller's end, short of the heartbeat after, want it open until that heartbeat", what, how())
	default:
	}
	looked, refused := logins.looked.Load(), logins.refused.Load()
	fake.Set(next)
	waitUntil(t, "the lookup of the caller of "+what+" by the first heartbeat after the caller's end to return", func() bool {
		return logins.returned() >= looked+1
	})
	if logins.refused.Load() == refused {
		t.Fatalf("%s: the first heartbeat after its caller's end found the caller still resolving, want it refused", what)
	}
	awaitClosed()
	if after := logins.afterEnd.Load(); after != 1 {
		t.Fatalf("%s closed after %d lookups of its caller that started once the caller had ended, want one, the heartbeat's after the end: "+
			"more says the socket outlived a lookup made after the end, none that the close was not that heartbeat's", what, after)
	}
}

type verifierClock struct {
	fake  *clocktest.Fake
	reads atomic.Int64

	mu   sync.Mutex
	from time.Time
	held chan struct{}
}

func (c *verifierClock) now() time.Time {
	now := c.fake.Now()
	c.reads.Add(1)
	c.mu.Lock()
	held := c.held
	if c.from.IsZero() || now.Before(c.from) {
		held = nil
	}
	c.mu.Unlock()
	if held != nil {
		<-held
	}
	return now
}

func (c *verifierClock) hold(t *testing.T, from time.Time) (release func()) {
	t.Helper()
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.from, c.held = from, held
	return release
}

func (rig *documentSocketTokenRig) openDocument(t *testing.T, room string, withCookie bool, beside http.Header) *syncedPeer {
	t.Helper()
	headers := beside.Clone()
	if headers == nil {
		headers = http.Header{}
	}
	if withCookie {
		headers.Set("Cookie", rig.cookie.Name+"="+rig.cookie.Value)
	}
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + room, sockets: rig.sockets,
		headers: headers, artifactID: room, doc: crdt.New(),
	}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	return peer
}

func presentedHeaders(presented *http.Request) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", presented.Header.Get("Authorization"))
	headers.Set("DPoP", presented.Header.Get("DPoP"))
	return headers
}

func driveHeartbeats(t testing.TB, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	checked := served.heartbeatChecks.Load()
	for range n {
		awaitArmedCountAt(t, fake, "the sockets' heartbeat", at, sockets)
		fake.Set(at)
		checked += int64(sockets)
		awaitHeartbeatChecks(t, served, checked, at)
		at = at.Add(every)
	}
	awaitArmedAt(t, fake, "the surviving socket's next heartbeat", at)
	return at
}

func awaitHeartbeatChecks(t testing.TB, served *server, checked int64, at time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("heartbeat %s to finish %d total checks", at.Format(time.RFC3339Nano), checked), func() (int64, bool) {
		completed := served.heartbeatChecks.Load()
		return completed, completed >= checked
	})
}

func TestDrivingAHeartbeatWaitsForItsDelayedResolution(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(time.Now())
		const heartbeat = time.Second
		served := &server{deps: Deps{Clock: fake, CredentialCheck: heartbeat}}
		entered, reply := make(chan struct{}), make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		handler := served.whileCallerResolves(func(*http.Request) error {
			close(entered)
			<-reply
			return nil
		}, nil, func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/ws/live", nil))
		done := make(chan struct{})
		go func() {
			defer close(done)
			driveHeartbeats(t, served, fake, fake.Now().Add(heartbeat), 1, heartbeat, 1)
		}()
		<-entered
		testwait.Idle(t, time.Second, "outlast testwait's 10 ms arm check on the bubble clock while the reply is blocked")
		select {
		case <-done:
			t.Error("heartbeat driver returned while the caller's resolution was still waiting for its reply")
		default:
		}
		close(reply)
		<-done
		if got := served.heartbeatChecks.Load(); got != 1 {
			t.Errorf("completed heartbeat checks = %d, want 1", got)
		}
	})
}

func checkedThrough(t *testing.T, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		at = driveHeartbeats(t, served, fake, at, 1, every, sockets)
		testwait.Eventually(t, "the room reads due at this check to answer", func() bool {
			return served.roomReadsAnswered.Load() >= served.roomReadsStarted.Load()
		})
	}
	return at
}

// The shared bearer is refused even beside a live cookie. A personal bearer gets its own
// socket, keeps it after the cookie ends, and loses it at the first check after local revocation.
// Control: reusing the admission instead of re-reading the bearer leaves the socket open.
func TestACookieDocumentSocketClosesThoughABearerRidesBesideIt(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	rig := newDocumentSocketTokenRig(t, heartbeat, fake, withBrokerTokenServer)
	rig.createSpec(t)
	read := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+rig.artifactID+"/text", nil)
	read.AddCookie(rig.cookie)
	response := httptest.NewRecorder()
	rig.api.ServeHTTP(response, read)
	if response.Code != http.StatusOK {
		t.Fatalf("the cookie-only document read answered %d %s, want 200", response.Code, response.Body.String())
	}
	url := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID
	status, heard, code := documentSocketAnswer(t, url, http.Header{
		"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value}, "Authorization": {"Bearer agent-token"},
	})
	if status != http.StatusUnauthorized || code != "DOC_SOCKET_CREDENTIAL_REFUSED" {
		t.Fatalf("shared bearer beside a valid cookie answered %d %s, want 401 DOC_SOCKET_CREDENTIAL_REFUSED", status, heard)
	}
	token := mintPersonalToken(t, rig.tokens.handler, brokerTestPerson, "mixed upgrade", []string{model.ScopePerson})
	lookups := rig.logins.looked.Load()
	peer := rig.openDocument(t, rig.artifactID, true, http.Header{"Authorization": {"Bearer " + token.Token}})
	first := fake.Now().Add(heartbeat)
	if err := rig.sessions.RevokeSessions(t.Context(), documentSocketPerson); err != nil {
		t.Fatal(err)
	}
	next := checkedThrough(t, rig.served, fake, first, 2, heartbeat, 1)
	peer.barrier(t)
	if got := rig.logins.looked.Load() - lookups; got != 0 {
		t.Fatalf("the bearer socket read the cookie %d times during upgrade and heartbeat, want none", got)
	}
	if response := dispatchRequest(t, rig.tokens.handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, brokerTestPerson); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the bearer: %d %s", response.Code, response.Body.String())
	}
	fake.Set(next) // checkedThrough stepped only armed checks and left this one armed.
	bound, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	select {
	case <-peer.connection().Ended:
	case <-bound.Done():
		t.Fatal("the bearer socket stayed open after the first credential check after revocation")
	}
}

// re-checks that cookie, and the broker is never asked about anything.
func TestADocumentSocketOutlivesItsHeartbeatsWhileItsCookieResolves(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	rig.createSpec(t)
	peer := rig.openDocument(t, rig.artifactID, true, nil)

	checkedThrough(t, rig.served, fake, opened.Add(heartbeat), 4, heartbeat, 1)
	peer.barrier(t)
	if asked := rig.broker.Count(); asked != 0 {
		t.Fatalf("the document socket's checks asked the broker %d times, want 0", asked)
	}
}

// A cookie-only socket stays open while its credential resolves and closes on the first
// credential check after sign-out. The rig has no cookie cache, so every check makes a lookup.
func TestADocumentSocketOpenedByItsCookieClosesOnceTheCookieEnds(t *testing.T) {
	t.Parallel()
	const check = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	rig := newDocumentSocketTokenRig(t, check, fake)
	rig.createSpec(t)
	peer := rig.openDocument(t, rig.artifactID, true, nil)
	next := resolvedThrough(t, rig.served, fake, fake.Now().Add(check), 4, check, rig.logins)
	peer.barrier(t)
	if err := rig.sessions.RevokeSessions(t.Context(), documentSocketPerson); err != nil {
		t.Fatal(err)
	}
	closesAtTheNextLookup(t, fake, next, rig.logins, "the cookie's document socket", peer.connection().Ended,
		func() string { return fmt.Sprintf("close frame %d", peer.connection().CloseFrame()) },
		func() {
			testwait.Receive(t, "the first credential check after sign-out to close the socket", peer.connection().Ended)
		})
	if dropped, err := peer.connection().DroppedWithoutCloseFrame(); !dropped {
		t.Fatalf("the revoked cookie's socket did not disconnect without a close frame: %v", err)
	}
}

// A presented broker token decides even when a valid cookie rides beside it. A project-scoped
// broker session that can read the document joins read-only, not as the writable cookie's person.
// An inactive token and a limited read-only broker token get the broker token's refusal.
func TestADocumentSocketUpgradePresentingATokenBesideACookieIsTheTokens(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, clocktest.New(time.Now()))
	rig.createSpec(t)
	url := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID
	for _, beside := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		status int
		code   string
	}{
		{"an inactive broker token", nil, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{"a limited read-only broker token", readOnlyToken, http.StatusForbidden, "READ_ONLY_TOKEN"},
		{"an eligible project-scoped broker session", liveNamedToken, http.StatusSwitchingProtocols, ""},
	} {
		caller := newBrokerCaller(t)
		var session string
		token := "a-token-beside-the-cookie: " + beside.name
		if beside.answer != nil {
			answer := beside.answer(caller.jkt)
			session = answer.Session
			rig.broker.Says(token, answer)
		}
		headers := presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, token, nil))
		looked := rig.logins.looked.Load()
		if beside.status == http.StatusSwitchingProtocols {
			peer := rig.openDocument(t, rig.artifactID, true, headers)
			if scope := tokenMessageScope(t, peer); scope != "readonly" {
				t.Errorf("%s beside a valid cookie: scope %q, want readonly", beside.name, scope)
			}
			registered := rig.documents.ConnectedActors(rig.artifactID)
			if len(registered) != 1 || registered[0].Kind != "session" || registered[0].ID != session {
				t.Fatalf("room registered %+v, want the broker session %q alone, not the cookie's person", registered, session)
			}
			requireEditDropped(t, rig.database, peer, rig.artifactID, "Typed through the project-scoped broker session beside a cookie.")
			peer.closeAndWait(t)
		} else if status, heard, code := documentSocketAnswer(t, url, http.Header{
			"Authorization": headers.Values("Authorization"), "DPoP": headers.Values("DPoP"),
			"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value},
		}); code != beside.code || status != beside.status {
			t.Errorf("%s beside a valid cookie: %d %s, want %d %s", beside.name, status, heard, beside.status, beside.code)
		}
		if got := rig.logins.looked.Load() - looked; got != 0 {
			t.Errorf("%s read the cookie %d times, want none", beside.name, got)
		}
	}
}

// A broker-issued token's heartbeat on a document socket stands on the admission that recorded
// it (seenDocumentSocket), since its proof is spent: with no admission recorded, a token the
// broker still holds live is refused, and the socket is not kept open on a heartbeat that read no
// project. The control asks the broker alone (callerStillResolves), which keeps the token.
func TestADocumentSocketHeartbeatRefusesABrokerTokenNoAdmissionRecorded(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-the-broker-issued"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	request := caller.presenting(t, http.MethodGet, "/ws/doc/0193b4c2-7d1e-7a00-8000-000000000001", token, nil)
	request = request.WithContext(context.WithValue(request.Context(), socketAdmissionKey{}, &socketAdmissionRecord{recorded: make(chan struct{})}))
	if err := rig.served.callerStillResolves(request); err != nil {
		t.Fatalf("the broker's answer for the token alone refused it (%v), want it live", err)
	}
	if err := rig.served.documentSocketStillResolves(request); !errors.Is(err, errSocketNotAdmitted) {
		t.Fatalf("a broker token's heartbeat with no admission recorded answered %v, want errSocketNotAdmitted", err)
	}
}

// A document socket's heartbeat starts only once its admission has recorded what admitted it
// (whileCallerResolves), so an admission that takes longer than a heartbeat is decided, not cut
// short. Here a broker token's upgrade waits in its read of the document's project
// (roomReadBy) behind a lock the row holds on the projects table, while the server's clock
// moves one heartbeat past the upgrade: no heartbeat is armed while it waits. Let go, the
// admission admits the socket, which syncs its document and arms its first heartbeat as the
// admission records itself, and the socket stays open through two heartbeats after that and
// still serves. Control: start the heartbeat with the request, as before; a heartbeat then comes
// mid-admission, finds no admission recorded for the broker token (errSocketNotAdmitted) and ends
// the request, so the upgrade is refused.
func TestADocumentSocketWhoseAdmissionOutlastsAHeartbeatIsAdmitted(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-admission-waits"
	answer := liveNamedTokenAt(caller.jkt, opened)
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	rig.broker.Says(token, answer)
	rig.createSpec(t)

	lock, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err := lock.Exec(t.Context(), `lock table public.projects in access exclusive mode`); err != nil {
		t.Fatalf("lock the projects table: %v", err)
	}

	headers := presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, token, nil))
	socketID := strconv.FormatInt(rig.sockets.next.Add(1), 10)
	headers.Set(socketHeader, socketID)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID, sockets: rig.sockets,
		headers: headers, artifactID: rig.artifactID, doc: crdt.New(),
	}
	type dialed struct {
		conn *docspeer.Peer
		err  error
	}
	dialing, stop := context.WithCancel(context.Background())
	answered := make(chan dialed, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		conn, err := docspeer.DialContext(dialing, peer.wsURL+"?schema_version="+version, headers, rig.artifactID, peer.doc)
		answered <- dialed{conn: conn, err: err}
	}()
	testcleanup.Add(t, func() {
		stop()
		<-returned
		select {
		case late := <-answered:
			if late.conn != nil {
				late.conn.Close()
			}
		default:
		}
	})
	const projectRead = "%/* project access: VisibleProjectsSQL */%"
	testwait.Until(t, "the upgrade's sight gate to wait on the projects lock", func() (int, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the upgrade answered (%v) before its admission waited on the lock, so this row proves nothing", got.err)
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), rig.database, projectRead)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})

	first := opened.Add(heartbeat)
	armed := fake.Armed()
	armedMidAdmission := slices.ContainsFunc(armed, first.Equal)
	if armedMidAdmission {
		t.Errorf("a heartbeat is armed for %s past the upgrade while its admission waits (deadlines armed: %v), want none until the admission records itself", heartbeat, armed)
	}
	reads := rig.verifierClock.reads.Load()
	fake.Set(first)
	if armedMidAdmission {
		waitUntil(t, "the heartbeat armed mid-admission to resolve the token (a read of the verifier's clock)", func() bool {
			return rig.verifierClock.reads.Load() > reads
		})
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatalf("let the admission go on: %v", err)
	}
	got := testwait.Receive(t, "the upgrade to answer once its admission went on past the lock", answered)
	if got.err != nil {
		t.Fatalf("the upgrade whose admission outlasted a heartbeat was refused (%v), want it admitted", got.err)
	}
	testcleanup.Add(t, got.conn.Close)
	conn := &docstest.Peer{Peer: got.conn}
	if _, err := conn.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the socket whose admission outlasted a heartbeat: %v", err)
	}
	peer.mu.Lock()
	peer.conn, peer.socketID = conn, socketID
	peer.mu.Unlock()
	peer.barrier(t)

	driveHeartbeats(t, rig.served, fake, first.Add(heartbeat), 2, heartbeat, 1)
	select {
	case <-conn.Ended:
		t.Fatalf("the socket whose admission outlasted a heartbeat ended after its first heartbeat, want it open")
	default:
	}
	peer.barrier(t)
}

// A socket admitted by a broker-issued token resolves that token again on each heartbeat
// (callerStillResolves), and never the cookie that may ride beside it: GET /ws/live opened with the
// token and no cookie at all, and GET /ws/doc/{room} opened with a person's token beside a cookie
// whose session ended before the upgrade, which the token admitted (decideDocumentSocketCaller) and
// which its heartbeats never look up (documentSocketStillResolves). The socket outlives several
// heartbeats while the broker holds the token live, and closes once the broker stops holding it
// live and the answer the verifier remembered from the upgrade's introspection has run out
// (`valid_for`). At the first heartbeat at or past that deadline, the verifier asks the broker.
// The live socket closes with 1008, and the document socket is dropped with
// no close frame. The heartbeats and the remembered answer's life run on one fake the row moves a
// heartbeat at a time (newDocumentSocketTokenRig), and the order is read off it.
//
// Each heartbeat resolves the token: the verifier reads its clock first on every Live call
// heartbeat after the row's three armed (driveHeartbeats), and still serves its page.
// fails, and it closes once the reads are let go with the fake standing at that heartbeat, so a
// verifier that keeps the answer past its life, or a product that waits on the server's clock
// before it closes a refused socket, leaves it open there. The broker is asked once after the
// upgrade, by that heartbeat: the ones before it were answered from the remembered answer, and the
// one at its end asked the broker no more than once. A live socket's pings and read deadline run on
// fakes no one moves (newDocumentSocketTokenRig), so no ping goes out and no pong the runner holds
// back ends the socket first.
func TestASocketOpenedByABrokerTokenResolvesThatTokenOnEveryHeartbeat(t *testing.T) {
	t.Parallel()
	for _, socket := range []struct {
		name string
		open func(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string, answer ciphertoken.Introspection) (open func() bool, serves func(t *testing.T), refused func(t *testing.T))
	}{
		{"GET /ws/live", func(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string, answer ciphertoken.Introspection) (func() bool, func(*testing.T), func(*testing.T)) {
			rig.broker.Says(token, answer)
			presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
			client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live", presentedHeaders(presented)).read()
			return client.open,
				func(t *testing.T) { client.sentNothingUnread(t, "a live socket whose token the broker holds live") },
				func(t *testing.T) {
					if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
						t.Fatalf("the live socket closed with %d %q once the broker stopped holding its token live, want 1008", closed.Code, closed.Text)
					}
				}
		}},
		{"GET /ws/doc/{room}, beside a cookie that ended before the upgrade", func(t *testing.T, rig *documentSocketTokenRig, caller *brokerCaller, token string, answer ciphertoken.Introspection) (func() bool, func(*testing.T), func(*testing.T)) {
			answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
			rig.broker.Says(token, answer)
			rig.createSpec(t)
			if err := rig.sessions.RevokeSessions(context.Background(), documentSocketPerson); err != nil {
				t.Fatalf("sign out: %v", err)
			}
			peer := rig.openDocument(t, rig.artifactID, true, presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, token, nil)))
			return func() bool {
					select {
					case <-peer.connection().Ended:
						return false
					default:
						return true
					}
				},
				peer.barrier,
				func(t *testing.T) {
					connection := peer.connection()
					testwait.Receive(t, "the document socket to close once the broker stopped holding its token live", connection.Ended)
					if dropped, err := connection.DroppedWithoutCloseFrame(); connection.CloseFrame() != 0 || !dropped {
						t.Fatalf("the document socket ended with close frame %d (its last read: %v), want the server dropping it with none", connection.CloseFrame(), err)
					}
					if lookups := rig.logins.looked.Load(); lookups != 0 {
						t.Fatalf("the document socket's heartbeats looked the cookie beside its token up %d times, want none: the token admitted it", lookups)
					}
				}
		}},
	} {
		t.Run(socket.name, func(t *testing.T) {
			t.Parallel()
			const heartbeat = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newDocumentSocketTokenRig(t, heartbeat, fake)
			caller := newBrokerCaller(t)
			const token = "a-token-holding-the-socket-open"
			answer := liveNamedTokenAt(caller.jkt, opened)
			open, serves, refused := socket.open(t, rig, caller, token, answer)
			asked := rig.broker.Count()
			lapsed := opened.Add(time.Duration(*answer.ValidFor) * time.Second)
			rig.logins.looked.Store(0)

			resolve := func(at time.Time) time.Time {
				t.Helper()
				reads := rig.verifierClock.reads.Load()
				next := driveHeartbeats(t, rig.served, fake, at, 1, heartbeat, 1)
				waitUntil(t, fmt.Sprintf("the heartbeat %s past the upgrade to resolve the token (a read of the verifier's clock)", at.Sub(opened)), func() bool {
					return rig.verifierClock.reads.Load() > reads
				})
				return next
			}

			next := opened.Add(heartbeat)
			for range 3 {
				next = resolve(next)
			}
			serves(t)

			rig.broker.Says(token, ciphertoken.Introspection{Active: false})
			for next.Before(lapsed) {
				next = resolve(next)
			}
			release := rig.verifierClock.hold(t, next)
			fake.Set(next)
			after := next.Add(heartbeat)
			armed := testwait.Until(t, "the heartbeat after the one at the remembered answer's end armed for "+after.Format(time.RFC3339Nano)+", or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
				armed := fake.Armed()
				return armed, !open() || slices.ContainsFunc(armed, after.Equal)
			})
			if !open() {
				t.Fatalf("the socket ended before the server took its heartbeat %s past the upgrade, the first at or past its remembered answer's end (deadlines armed: %v), want it open until that heartbeat: an earlier one closed it",
					next.Sub(opened), armed)
			}
			release()
			refused(t)
			if introspections := rig.broker.Count() - asked; introspections != 1 {
				t.Fatalf("the socket closed after %d introspections since its upgrade, want 1, the heartbeat's at the remembered answer's end: the heartbeats before it are answered from that answer, "+
					"and one that kept it past the introspection that refused it asks again", introspections)
			}
		})
	}
}

func (rig *documentSocketTokenRig) openLiveSocket(t *testing.T, caller *brokerCaller, token string) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+liveSocketPattern,
		presentedHeaders(caller.presenting(t, http.MethodGet, liveSocketPattern, token, nil))).read()
}

func TestADocumentSocketsHeartbeatPresentsNoSpentProof(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-upgrade-spent-its-proof"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	reads := rig.verifierClock.reads.Load()

	driveHeartbeats(t, rig.served, fake, opened.Add(heartbeat), 4, heartbeat, 1)
	peer.barrier(t)
	if asked := rig.verifierClock.reads.Load() - reads; asked < 3 {
		t.Fatalf("over three heartbeats the socket asked the verifier %d times, want once each: the heartbeat does not ask after the token", asked)
	}
}

func TestADocumentSocketClosesWhenTheBrokerRevokesItsToken(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-the-broker-revokes"
	answer := liveNamedToken(caller.jkt)
	rig.broker.Says(token, answer)
	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	asked := rig.broker.Count()
	lapsed := opened.Add(time.Duration(*answer.ValidFor) * time.Second)

	resolve := func(at time.Time) time.Time {
		t.Helper()
		reads := rig.verifierClock.reads.Load()
		next := driveHeartbeats(t, rig.served, fake, at, 1, heartbeat, 1)
		if rig.verifierClock.reads.Load() <= reads {
			t.Fatalf("the heartbeat %s past the upgrade did not read the verifier's clock", at.Sub(opened))
		}
		return next
	}

	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	next := opened.Add(heartbeat)
	for next.Before(lapsed) {
		next = resolve(next)
	}
	release := rig.verifierClock.hold(t, next)
	fake.Set(next)
	after := next.Add(heartbeat)
	ended := peer.connection().Ended
	isOpen := func() bool {
		select {
		case <-ended:
			return false
		default:
			return true
		}
	}
	armed := testwait.Until(t, "the heartbeat after the one at the remembered answer's end armed for "+after.Format(time.RFC3339Nano)+", or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, !isOpen() || slices.ContainsFunc(armed, after.Equal)
	})
	if !isOpen() {
		t.Fatalf("the document socket ended before the server took its heartbeat %s past the upgrade, the first at or past its remembered answer's end (deadlines armed: %v), want it open until that heartbeat: an earlier one closed it",
			next.Sub(opened), armed)
	}
	release()
	testwait.Receive(t, "the document socket whose token the broker revoked to close at the first heartbeat at or past its remembered answer's end", ended)
	connection := peer.connection()
	dropped, err := connection.DroppedWithoutCloseFrame()
	if code := connection.CloseFrame(); code != 0 {
		t.Fatalf("the document socket whose token the broker revoked closed with a close frame of %d (its last read: %v), want none: the server dropping it", code, err)
	}
	if !dropped {
		t.Fatalf("the document socket whose token the broker revoked did not end in a transport disconnect: last read: %v", err)
	}
	if introspections := rig.broker.Count() - asked; introspections != 1 {
		t.Fatalf("the document socket closed after %d introspections since its upgrade, want 1, the heartbeat's at the remembered answer's end", introspections)
	}
}

func TestATokenSocketOutlivesAnEmptiedAddressBucket(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	from := time.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Hour, Burst: 1}
		o.Now = func() time.Time {
			beats := fake.Now().Sub(opened) / heartbeat
			return from.Add(beats * (oauthwire.MaxValidFor + time.Second))
		}
	}))
	rig.createSpec(t)
	var stillLive atomic.Int64
	rig.served.brokerTokenCheck = func(r *http.Request) error {
		err := rig.served.brokerTokenStillLive(r)
		if err == nil {
			stillLive.Add(1)
		}
		return err
	}
	door := openedDoor(t, rig.server, rig.artifactID, rig.cookie)
	caller := newBrokerCaller(t)
	const token = "a-token-holding-both-sockets-open"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	live := rig.openLiveSocket(t, caller, token)
	document := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))

	emptying := door.knock(t, door.presenting(t, caller, "a-token-that-empties-the-bucket"))
	if emptying.opened || emptying.status != http.StatusUnauthorized || refusalCode([]byte(emptying.body)) != "BROKER_TOKEN_NOT_ACTIVE" {
		t.Fatalf("the token the broker does not hold live was answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", emptying.status, strings.TrimSpace(emptying.body))
	}
	asked := rig.broker.Count()

	for beat := 1; beat <= 3; beat++ {
		at := opened.Add(time.Duration(beat) * heartbeat)
		awaitArmedCountAt(t, fake, "both sockets' heartbeat", at, 2)
		fake.Set(at)
		testwait.Until(t, fmt.Sprintf("both sockets' checks at heartbeat %d to find the token live", beat), func() (int64, bool) {
			checked := stillLive.Load()
			return checked, checked >= int64(2*beat)
		})
	}
	if again := rig.broker.Count() - asked; again < 3 {
		t.Fatalf("over three heartbeats the sockets asked the broker %d times, want at least once a heartbeat: the row does not hold the bucket against the heartbeat's own introspections", again)
	}
	document.barrier(t)
	if !live.open() {
		t.Fatalf("the live socket ended (%v) with its token live and the address's bucket empty", live.err)
	}

	const fresh = "a-fresh-token-from-the-same-address"
	rig.broker.Says(fresh, liveNamedToken(caller.jkt))
	if answer := door.knock(t, door.presenting(t, caller, fresh)); answer.opened || answer.status != http.StatusTooManyRequests || refusalCode([]byte(answer.body)) != "BROKER_TOKEN_RATE_LIMITED" {
		t.Fatalf("a fresh live token from the same address was answered %d %s, want 429 BROKER_TOKEN_RATE_LIMITED: the bucket did not stay empty",
			answer.status, strings.TrimSpace(answer.body))
	}
}

func TestADocumentSocketClosesOnASchemaSwitchWhateverAdmittedIt(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-the-schema-switch-closes"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	byToken := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	byCookie := rig.openDocument(t, rig.artifactID, true, nil)

	if closed := rig.documents.CloseDocumentSockets(); closed != 2 {
		t.Fatalf("the schema switch closed %d document sockets, want both, the token's and the cookie's", closed)
	}
	for _, socket := range []struct {
		name string
		peer *syncedPeer
	}{{"the token's socket", byToken}, {"the cookie's socket", byCookie}} {
		testwait.Receive(t, socket.name+" to close on the schema switch", socket.peer.connection().Ended)
		if code := socket.peer.connection().CloseCode(); code != contracts.DocumentSchemaCloseCode {
			t.Errorf("%s closed with %d on the schema switch, want %d", socket.name, code, contracts.DocumentSchemaCloseCode)
		}
	}
}

const poolMarkSocketPath = "/ws/doc/1d1d1d1d-0000-4000-8000-000000000001"

func TestASocketHeartbeatTakesAPoolMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	_, _, deps := newTestServer(t, testServerOptions{clock: fake})
	served := directServer(deps)
	held, release := poolguard.HoldsConnection(t.Context())
	defer release()
	requestContext, cancel := context.WithCancel(held)
	testcleanup.Add(t, cancel)
	checked := make(chan error, 1)
	handler := served.whileCallerResolves(func(check *http.Request) error {
		select {
		case checked <- poolguard.Check(check.Context()):
		default:
		}
		return nil
	}, nil, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(requestContext, http.MethodGet, poolMarkSocketPath, nil))
	first := opened.Add(deps.CredentialCheck)
	fake.AwaitArmedAt(t, "the socket's first heartbeat", first)
	fake.Set(first)
	if err := testwait.Receive(t, "the heartbeat's check to read its own pool mark", checked); err != nil {
		t.Fatalf("the heartbeat's check found its pool mark holding a connection (%v) while the request's mark held one: it shares the request's mark", err)
	}
}
