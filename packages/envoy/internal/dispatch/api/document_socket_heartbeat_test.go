package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	rig := &documentSocketTokenRig{verifierClock: &verifierClock{fake: fake}}
	var beats clock.Clock
	var verifierOptions []func(*ciphertoken.Options)
	if fake != nil {
		beats = fake
		verifierOptions = append(verifierOptions, func(options *ciphertoken.Options) { options.Now = rig.verifierClock.now })
	}
	verifierOptions = append(verifierOptions, config.verifier...)
	if config.brokerTokenServer {
		rig.tokens = newBrokerTokenRigOn(t, testServerOptions{}, verifierOptions...)
		rig.database, rig.broker, rig.verifier = rig.tokens.database, rig.tokens.broker, rig.tokens.deps.BrokerTokens
	} else {
		rig.broker = ciphertokentest.NewStubBroker(t)
		rig.database = storetest.Open(t)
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
		BrokerTokens: rig.verifier, CredentialCheck: check, Clock: beats,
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

// (refuseDocumentSocketCredential), that socket's checks and project reads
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

// resolvedThrough moves fake, the server's clock, through n heartbeats of the one socket open, from
// first, each every after the one before (driveHeartbeats), and waits for each of those heartbeats'
// lookups of the socket's caller (logins) to return: the lookups that return past those started
// before the first move are the heartbeats' own, since no heartbeat comes before the row moves
// there, and a heartbeat that skips a beat or keeps an answer past one leaves the wait short. It
// fails the test when one of them refused the caller, so a socket read open once it returns was
// left open by each of the n heartbeats, and answers the heartbeat after them, which the socket has
// armed.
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

// driveHeartbeats moves fake through n heartbeats, starting with no check in flight. It waits
// for all sockets to arm each heartbeat, then waits for their checks to finish before moving
// the clock again. The server arms the next heartbeat before checking, so the arm alone does
// not tell the test that a check has finished reading or caching its answer.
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

// checkedThrough waits for the credential and room reads driven by each check.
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

func TestACookieDocumentSocketClosesThoughABearerRidesBesideIt(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	for _, beside := range []struct {
		name   string
		bearer func(*testing.T, *documentSocketTokenRig) string
	}{
		{"the shared bearer", func(*testing.T, *documentSocketTokenRig) string { return "agent-token" }},
		{"a personal token that writes", func(t *testing.T, rig *documentSocketTokenRig) string {
			return mintPersonalToken(t, rig.tokens.handler, brokerTestPerson, "a writer", []string{model.ScopePerson}).Token
		}},
	} {
		t.Run(beside.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newDocumentSocketTokenRig(t, heartbeat, fake, withBrokerTokenServer)
			rig.createSpec(t)
			authorization := "Bearer " + beside.bearer(t, rig)
			peer := rig.openDocument(t, rig.artifactID, true, http.Header{"Authorization": {authorization}})
			looked := rig.logins.looked.Load()

			// While the cookie resolves the socket outlives several heartbeats and still
			// answers its editor. The server arms its next heartbeat before it checks the
			// caller, so the fifth is armed before the fourth check's lookup may have run;
			// resolvedThrough waits for that lookup to return, so the fourth check finds the
			// session and the fifth is the one that refuses, however late a loaded machine runs
			// the fourth.
			next := resolvedThrough(t, rig.served, fake, opened.Add(heartbeat), 4, heartbeat, rig.logins)
			peer.barrier(t)

			if err := rig.sessions.RevokeSessions(context.Background(), documentSocketPerson); err != nil {
				t.Fatalf("sign out: %v", err)
			}
			closesAtTheNextLookup(t, fake, next, rig.logins, "the document socket", peer.connection().Ended,
				func() string { return fmt.Sprintf("close frame %d", peer.connection().CloseFrame()) },
				func() {
					testwait.Receive(t, "the document socket to close at the first heartbeat after its cookie's session ended, though "+
						beside.name+" rides beside it", peer.connection().Ended)
				})
			if lookups := rig.logins.looked.Load() - looked; lookups < 5 {
				t.Fatalf("the socket's checks looked the cookie up %d times over five checks, want once each: it asks less often than CredentialCheck", lookups)
			}
			connection := peer.connection()
			dropped, err := connection.DroppedWithoutCloseFrame()
			if code := connection.CloseFrame(); code != 0 {
				t.Fatalf("the document socket closed with a close frame of %d (its last read: %v), want none: the server dropping it", code, err)
			}
			if !dropped {
				t.Fatalf("the document socket did not end in a transport disconnect: last read: %v", err)
			}
			if asked := rig.broker.Count(); asked != 0 {
				t.Fatalf("the document socket's checks asked the broker %d times, want 0", asked)
			}
			if whoami := rig.serve(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, authorization, "")); whoami.Code != http.StatusOK {
				t.Fatalf("the bearer beside the cookie no longer resolves on the API (status=%d body=%s), so the close says nothing of the cookie",
					whoami.Code, whoami.Body.String())
			}
		})
	}
}

func TestADocumentSocketOutlivesItsHeartbeatsWhileItsCookieResolves(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	for _, beside := range []struct {
		name    string
		headers http.Header
	}{
		{"the cookie alone", nil},
		{"the cookie beside the shared bearer", http.Header{"Authorization": {"Bearer agent-token"}}},
	} {
		t.Run(beside.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newDocumentSocketTokenRig(t, heartbeat, fake)
			rig.createSpec(t)
			peer := rig.openDocument(t, rig.artifactID, true, beside.headers)

			// The server re-checks the cookie at each heartbeat. The barrier confirms the socket
			// still answers once all four checks have returned.
			driveHeartbeats(t, rig.served, fake, opened.Add(heartbeat), 4, heartbeat, 1)
			peer.barrier(t)
			if asked := rig.broker.Count(); asked != 0 {
				t.Fatalf("the document socket's checks asked the broker %d times, want 0", asked)
			}
		})
	}
}

func TestALiveSocketOpenedByABrokerTokenResolvesThatTokenOnEveryHeartbeat(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-holding-the-live-socket-open"
	answer := liveNamedToken(caller.jkt)
	rig.broker.Says(token, answer)
	presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live", presentedHeaders(presented)).read()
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

	next := opened.Add(heartbeat)
	for range 3 {
		next = resolve(next)
	}
	client.sentNothingUnread(t, "a live socket whose token the broker holds live")

	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	for next.Before(lapsed) {
		next = resolve(next)
	}
	release := rig.verifierClock.hold(t, next)
	fake.Set(next)
	after := next.Add(heartbeat)
	armed := testwait.Until(t, "the heartbeat after the one at the remembered answer's end armed for "+after.Format(time.RFC3339Nano)+", or the socket's end (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, !client.open() || slices.ContainsFunc(armed, after.Equal)
	})
	if !client.open() {
		t.Fatalf("the live socket ended (%v) before the server took its heartbeat %s past the upgrade, the first at or past its remembered answer's end (deadlines armed: %v), want it open until that heartbeat: an earlier one closed it",
			client.err, next.Sub(opened), armed)
	}
	release()
	if closed := client.closeError(t); closed.Code != gws.ClosePolicyViolation {
		t.Fatalf("the live socket closed with %d %q at the first heartbeat at or past its remembered answer's end, once the broker stopped holding its token live, want 1008", closed.Code, closed.Text)
	}
	if introspections := rig.broker.Count() - asked; introspections != 1 {
		t.Fatalf("the live socket closed after %d introspections since its upgrade, want 1, the heartbeat's at the remembered answer's end: the heartbeats before it are answered from that answer, "+
			"and one that kept it past the introspection that refused it asks again", introspections)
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

// poolMarkSocketPath is the path TestASocketHeartbeatTakesAPoolMarkOfItsOwn sends its socket's
// request to; no other test sends one there.
const poolMarkSocketPath = "/ws/doc/1d1d1d1d-0000-4000-8000-000000000001"

// A socket's heartbeat checks its caller on a pool mark of its own (poolguard.ForConcurrentWorker),
// never the request's. The document socket's heartbeat runs inside trackTransactions, so the
// request it copies carries the mark of the goroutine that admits and serves the socket, which may
// hold a pooled connection while the heartbeat reads: a shared mark would refuse the heartbeat's
// read (poolguard.ErrNestedAcquire), close a sound socket, and let either goroutine's release clear
// the other's hold. The row holds a connection on the request's mark (poolguard.HoldsConnection)
// and moves the server's fake clock to the first heartbeat; the check that heartbeat runs reads
// whether its own context's mark holds a connection (poolguard.Check), which must answer nil.
//
// Control: the check's context built with poolguard.WithTransactionTracking, which keeps the
// request's mark, answers poolguard.ErrNestedAcquire, and the row fails.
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
