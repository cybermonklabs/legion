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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/reearth/ygo/crdt"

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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// documentSocketTokenRig is a server whose people sign in with a session cookie, as
// newCookieServerOn's do, and whose agents present tokens the secrets broker issued, as
// newBrokerTokenRig's do: the one server where a request can carry both, a cookie and a token
// beside it. The API and the document service share one cookie identity, as cmd/dispatch hands
// them one. A rig made with verifyingServiceAccounts verifies service-account tokens too
// (Deps.OIDC), as a deployment that serves its fleet's pods does, and one made with
// withBrokerTokenServer has newBrokerTokenRig's server beside its own, on the same database.
type documentSocketTokenRig struct {
	// broker is the stub secrets broker the verifier asks: it answers what a test says a token is.
	broker *ciphertokentest.StubBroker
	// verifier is the broker-token check this server decides tokens with (Deps.BrokerTokens).
	verifier *ciphertoken.Verifier
	// database is the system store the server runs on, traced (statements, specWriterReads); the
	// server's API and document service read under a viewer on the request store beside it.
	database *store.Store
	// tokens is newBrokerTokenRig's server on the same database, with the same stub broker and
	// verifier, on a rig made withBrokerTokenServer, and nil on any other. It is sent no socket: a
	// test mints a person's agent token there (mintPersonalToken on its handler,
	// readOnlyPersonalTokens), or makes there the writes of people the rig's cookie does not sign
	// in (specWriterServer).
	tokens *brokerTokenRig
	// serviceTokens is the issuer of the service-account tokens this server verifies, and
	// serviceVerifies the verifier it verifies them with, counting the tokens it is asked to
	// verify: both nil on a rig made without verifyingServiceAccounts.
	serviceTokens   *serviceTokenIssuer
	serviceVerifies *countedServiceVerifier
	// statements records each statement the server's pool runs (poolStatements), and
	// specWriterReads each read of the spec-writer rule it runs (specWriterOfIssueSQL).
	statements      *poolStatements
	specWriterReads *specWriterReads
	sessions        *store.PgSessionStore
	// logins is the API's Identity: the cookie identity the document service shares, counting
	// the lookups made through it (countedLogins).
	logins *countedLogins
	// verifierClock is the verifier's clock (Options.Now) on a rig made with a fake: the server's
	// fake, read through a stand-in that counts the reads and can hold them (verifierClock).
	verifierClock *verifierClock
	// served is the server register mounted, whose brokerTokenHeartbeat a row replaces before the
	// server takes a socket, and documents its document service.
	served    *server
	documents *docs.Service
	cookie    *http.Cookie
	// api is the server's mux, which createSpec's requests reach as the signed-in person's.
	api     http.Handler
	server  *httptest.Server
	sockets *servedSockets
	// artifactID is the spec's document, once createSpec has made it.
	artifactID string
}

// documentSocketPerson is the person signed in on a documentSocketTokenRig.
const documentSocketPerson = "alice@d.example"

// documentSocketRigConfig is what newDocumentSocketTokenRig's options set: the options its
// broker-token verifier takes after the rig's own, whether its server verifies service-account
// tokens, and whether newBrokerTokenRig's server stands beside it.
type documentSocketRigConfig struct {
	verifier          []func(*ciphertoken.Options)
	serviceAccounts   bool
	brokerTokenServer bool
}

// brokerTokenOptions applies options to the rig's broker-token verifier's options after the rig's
// own, for a test that needs a bucket it can empty or a broker that does not answer.
func brokerTokenOptions(options ...func(*ciphertoken.Options)) func(*documentSocketRigConfig) {
	return func(config *documentSocketRigConfig) { config.verifier = append(config.verifier, options...) }
}

// verifyingServiceAccounts makes the rig's server verify service-account tokens (Deps.OIDC) with
// an issuer of the rig's own (serviceTokens, serviceVerifies). A rig made without it has no such
// verifier: its Deps.OIDC is nil.
func verifyingServiceAccounts(config *documentSocketRigConfig) { config.serviceAccounts = true }

// withBrokerTokenServer builds newBrokerTokenRig's server beside the rig's own, on the same
// database, with the same stub broker and verifier (tokens), for a row that mints a person's agent
// token or writes as people the rig's cookie does not sign in. A rig made without it builds its
// own server alone.
func withBrokerTokenServer(config *documentSocketRigConfig) { config.brokerTokenServer = true }

// newDocumentSocketTokenRig signs documentSocketPerson in with a session cookie on a server whose
// sockets resolve their caller every heartbeat. The verifier is built as newBrokerTokenRig builds
// its own (stubBrokerTokens), so it is the one every broker-token test drives: a stub broker, the
// replay table on this rig's database, and the switches cmd/dispatch sets on it, with the
// brokerTokenOptions of options applied after the rig's own. The rig builds that one server only,
// where newBrokerTokenRig would build a second that no row sends a request, unless options hold
// withBrokerTokenServer. The server's heartbeats (Deps.Clock) and the verifier's remembered
// answers (Options.Now, through verifierClock) both run on fake, which a row moves a heartbeat at
// a time (driveHeartbeats), and on the real clock where fake is nil. A live socket's pings
// (Deps.LiveSocketPingClock) and read deadline (Deps.LiveSocketClock) run on fakes no one moves,
// so no ping goes out and no pong the runner holds back ends one: the heartbeats the rows move
// through are the server's clock's alone. The server is register's own, as
// newRegisteredTestServer's is, so a row can replace a check of it (served).
func newDocumentSocketTokenRig(t *testing.T, heartbeat time.Duration, fake *clocktest.Fake, options ...func(*documentSocketRigConfig)) *documentSocketTokenRig {
	t.Helper()
	ctx := context.Background()
	var config documentSocketRigConfig
	for _, option := range options {
		option(&config)
	}
	rig := &documentSocketTokenRig{verifierClock: &verifierClock{fake: fake}, statements: &poolStatements{}, specWriterReads: &specWriterReads{}}
	var beats clock.Clock
	var verifierOptions []func(*ciphertoken.Options)
	if fake != nil {
		beats = fake
		verifierOptions = append(verifierOptions, func(options *ciphertoken.Options) { options.Now = rig.verifierClock.now })
	}
	verifierOptions = append(verifierOptions, config.verifier...)
	tracer := multitracer.New(rig.statements, rig.specWriterReads)
	if config.brokerTokenServer {
		rig.tokens = newBrokerTokenRigOn(t, testServerOptions{tracer: tracer}, verifierOptions...)
		rig.database, rig.broker, rig.verifier = rig.tokens.database, rig.tokens.broker, rig.tokens.deps.BrokerTokens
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
	rig.sessions = store.NewPgSessionStore(rig.database.Pool)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions}
	rig.logins = &countedLogins{Identity: person}
	broker := events.NewBroker()
	stores := testDeps(t, rig.database)
	rig.documents = docs.New(docs.Deps{Store: rig.database, Request: stores.Store, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), rig.documents) })
	deps, err := NewDeps(DepsInput{
		Store: stores.Store, System: stores.System, Identity: rig.logins, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: rig.documents, Events: broker, OIDC: serviceVerifier,
		BrokerTokens: rig.verifier, StreamHeartbeat: heartbeat, Clock: beats,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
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

	// A session cookie is issued at sign-in, and a sign-in records the person.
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

// createSpec gives documentSocketPerson an issue whose spec she can open, created through the API
// with her cookie, and keeps the spec's document as rig.artifactID. Only a row that opens a
// document socket calls it: an issue's create is the heaviest request of the rig, and it leaves a
// room the document service settles at shutdown, which a row of the live socket alone would pay
// for nothing.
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

// specWriterReads records each read of the spec-writer rule a traced pool runs (judgeSpecWriter's
// specWriterOfIssueSQL), by the session it judges and the issue whose chain it reads: once as the
// statement starts, and once its answer has been read, which is before the rule has decided on it.
// A read a request pool sends under a viewer goes in a batch with its settings (store's
// sendPipeline), which pgx traces once its answer has been read, so such a read is recorded as
// started and answered at once.
type specWriterReads struct {
	mu                sync.Mutex
	started, answered []judgedWrite
}

// judgedWrite is what one read of the spec-writer rule judges: the session, and the issue.
type judgedWrite struct{ session, issue string }

// specWriterReadKey carries a read's judgedWrite from its start to its end.
type specWriterReadKey struct{}

// judgedWriteOf is what a statement of sql with args judges, when it is a read of the spec-writer
// rule over an issue's chain.
func judgedWriteOf(sql string, args []any) (judgedWrite, bool) {
	if sql != specWriterOfIssueSQL || len(args) != 2 {
		return judgedWrite{}, false
	}
	session, _ := args[0].(string)
	issue, _ := args[1].(string)
	return judgedWrite{session: session, issue: issue}, true
}

func (s *specWriterReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read, ok := judgedWriteOf(data.SQL, data.Args)
	if !ok {
		return ctx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, read)
	return context.WithValue(ctx, specWriterReadKey{}, read)
}

func (s *specWriterReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, ok := ctx.Value(specWriterReadKey{}).(judgedWrite); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.answered = append(s.answered, read)
	}
}

func (s *specWriterReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *specWriterReads) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	read, ok := judgedWriteOf(data.SQL, data.Args)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, read)
	s.answered = append(s.answered, read)
}

func (s *specWriterReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// specWriterReadMark is how many reads had started and how many had been answered at a moment.
type specWriterReadMark struct{ started, answered int }

// mark is where the reads stand now, for since.
func (s *specWriterReads) mark() specWriterReadMark {
	s.mu.Lock()
	defer s.mu.Unlock()
	return specWriterReadMark{started: len(s.started), answered: len(s.answered)}
}

// since answers the reads that started after mark, and how many reads of want were answered
// after it.
func (s *specWriterReads) since(mark specWriterReadMark, want judgedWrite) (started []judgedWrite, answered int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, read := range s.answered[mark.answered:] {
		if read == want {
			answered++
		}
	}
	return append([]judgedWrite(nil), s.started[mark.started:]...), answered
}

// countedLogins is an Identity that counts the lookups made through it: those that start
// (looked), those that return with the caller resolved (resolved) or refused (refused), and those
// that start once the test has said the caller ended (end). On the rigs that take it it is the
// API's Identity, whose callers once the setup's requests have answered are the sockets: the
// document socket's credential rule at the upgrade of a socket a cookie opens
// (refuseDocumentSocketCredential), that socket's heartbeat (documentSocketStillResolves,
// signInStillResolves), and the live socket's callerStillResolves for a caller with no bearer. A
// lookup counts as after the end when it starts after end, so one already under way when the
// caller ended, which may find them either way, is not counted.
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

// end marks the caller ended: every lookup that starts from now on is counted apart.
func (c *countedLogins) end() { c.ended.Store(true) }

// returned is how many of the lookups have returned, either way.
func (c *countedLogins) returned() int64 { return c.resolved.Load() + c.refused.Load() }

// resolvedThrough moves fake, the server's clock, through n heartbeats of the one socket open, from
// first, each every after the one before (driveHeartbeats), and waits for each of those heartbeats'
// lookups of the socket's caller (logins) to return: the lookups that return past those started
// before the first move are the heartbeats' own, since no heartbeat comes before the row moves
// there, and a heartbeat that skips a beat or keeps an answer past one leaves the wait short. It
// fails the test when one of them refused the caller, so a socket read open once it returns was
// left open by each of the n heartbeats, and answers the heartbeat after them, which the socket has
// armed.
func resolvedThrough(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, logins *countedLogins) time.Time {
	t.Helper()
	looked, refused := logins.looked.Load(), logins.refused.Load()
	next := driveHeartbeats(t, fake, first, n, every, 1)
	waitUntil(t, fmt.Sprintf("the lookups of the socket's caller by the %d heartbeats the row moved through to return", n), func() bool {
		return logins.returned() >= looked+int64(n)
	})
	if refusals := logins.refused.Load() - refused; refusals != 0 {
		t.Fatalf("%d of the lookups by the %d heartbeats the row moved through refused the socket's caller, want none: the caller has not ended", refusals, n)
	}
	return next
}

// closesAtTheNextLookup checks that the one socket open, whose caller the row has just ended,
// closes at the first heartbeat after the end and at no other. The row calls it with fake, the
// server's clock, standing at the last heartbeat it moved through while the caller resolved
// (resolvedThrough), and next, the heartbeat after that one, which the socket has armed. It marks
// the caller ended (logins.end), so every lookup that starts from then on is counted apart. It
// fails when the socket has ended already (ended is closed, and how says how it ended): every
// lookup so far found the caller, so the socket is open with the fake short of next unless it
// closed at an earlier heartbeat. It then moves fake to next, waits for that heartbeat's lookup
// of the caller to return, and fails at once when the lookup did not refuse the caller: one that
// found the ended caller still resolving, as one served from a cache of the caller's state would,
// leaves the socket open with the fake at next. It waits for the close (awaitClosed, which also
// checks the close is the one the row wants), and last fails unless the lookup at next is the one
// lookup that started once the caller had ended: more says the socket outlived a lookup made after
// the end, and none that the close was not that heartbeat's. what names the socket in each
// failure.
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

// verifierClock is the broker-token verifier's clock (Options.Now) on a documentSocketTokenRig
// made with a fake: the rig's fake, the server's clock, read through a stand-in that counts the
// reads. Every Verify and LiveUntil call reads it first (Verifier.known), so a socket's heartbeat
// that asks after a broker token reads it at least once, and a remembered answer costs that one
// read alone. hold makes the reads made once the fake has reached a moment wait until the test
// lets them go, so a row reads the server between a heartbeat's start and that heartbeat's check
// of the token.
type verifierClock struct {
	fake  *clocktest.Fake
	reads atomic.Int64

	mu sync.Mutex
	// from is the moment from which a read waits for held to close; a zero from holds none.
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

// hold makes every read made with the fake at from or past it wait until the release it answers
// runs. The test's cleanup runs it too, so no read outlives a test that failed first.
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

// openDocument opens room's document socket as the dashboard's editor does, with every header of
// beside on the upgrade, and the person's cookie beside them when withCookie, and closes it when
// the test ends.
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

// presentedHeaders are the credential headers of presented, the request a broker caller sends:
// its token under the DPoP scheme and the proof that goes beside it.
func presentedHeaders(presented *http.Request) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", presented.Header.Get("Authorization"))
	headers.Set("DPoP", presented.Header.Get("DPoP"))
	return headers
}

// driveHeartbeats moves fake through n of the server's heartbeats from first, each one heartbeat
// after the one before, waiting before each move for every one of the sockets open to have armed
// it there, and answers the heartbeat after them once one is armed. The server arms its next
// heartbeat before it resolves its caller again and receives that heartbeat only once the check has
// returned, so each heartbeat seen armed proves every check two or more heartbeats before it found
// the caller still resolving.
func driveHeartbeats(t *testing.T, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		awaitArmedCountAt(t, fake, "the sockets' heartbeat", at, sockets)
		fake.Set(at)
		at = at.Add(every)
	}
	awaitArmedAt(t, fake, "the socket's heartbeat after the ones the row moved through", at)
	return at
}

// A document socket the sign-in cookie admitted re-checks that cookie on each heartbeat, and
// nothing the request carries beside it (documentSocketStillResolves, signInStillResolves). A
// bearer sent beside the cookie admitted nothing, and must not keep the socket open once the
// cookie's session has ended: not the shared bearer, and not a personal token that writes, each of
// which the API on the same server still resolves after the close. The socket stays open while the
// cookie resolves, with the bearer beside it, and closes at the first heartbeat after the session's
// end, the broker never asked. The heartbeats are on the server's clock, a fake the row moves one
// heartbeat at a time, and the order is read off it and off the heartbeat's lookups of the cookie
// (countedLogins): each of the four heartbeats the row moves through while the cookie resolves
// looks it up and finds it (resolvedThrough), so a heartbeat that asks every second tick or keeps
// an answer it stored fails; the socket is open after the sign-out with the fake standing at the
// last of them, so the close comes at no earlier heartbeat; and it closes once the fake reaches
// the heartbeat after, whose lookup is the one lookup that started once the session had ended
// (closesAtTheNextLookup), so the close is that heartbeat's and no lookup found the ended session
// still resolving, as one served from a cache of the session's state would. A product that waits
// on the server's clock before it closes a refused socket never closes it while the fake stands
// there.
//
// Control: callerStillResolves reused as the document socket's heartbeat resolves the bearer beside
// the cookie (optionalActor) and looks no cookie up, which keeps the socket open after the
// sign-out, and the row fails at its wait for the first heartbeat after the end to look the cookie
// up.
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
			next := resolvedThrough(t, fake, opened.Add(heartbeat), 4, heartbeat, rig.logins)
			peer.barrier(t)

			if err := rig.sessions.RevokeSessions(context.Background(), documentSocketPerson); err != nil {
				t.Fatalf("sign out: %v", err)
			}
			// Every check so far found the session, so with the fake standing at the fourth
			// heartbeat the socket is open: the close has not come at an earlier heartbeat. It
			// closes at the fifth, whose lookup is the one that started after the sign-out.
			closesAtTheNextLookup(t, fake, next, rig.logins, "the document socket", peer.connection().Ended,
				func() string { return fmt.Sprintf("close frame %d", peer.connection().CloseFrame()) },
				func() {
					testwait.Receive(t, "the document socket to close at the first heartbeat after its cookie's session ended, though "+
						beside.name+" rides beside it", peer.connection().Ended)
				})
			// Five heartbeats ran, the four the row moved through and the one after the sign-out,
			// and each looks the cookie up.
			if lookups := rig.logins.looked.Load() - looked; lookups < 5 {
				t.Fatalf("the socket's heartbeat looked the cookie up %d times over five heartbeats, want once each: it asks less often than StreamHeartbeat", lookups)
			}
			// The heartbeat cancels the connection's context with no close code, so ygo drops
			// the socket without a close frame. The peer can read that drop as the end of the
			// stream or as a reset, so the test reads the frame the peer received (CloseFrame),
			// not gorilla's status for the drop.
			connection := peer.connection()
			dropped, err := connection.DroppedWithoutCloseFrame()
			if code := connection.CloseFrame(); code != 0 {
				t.Fatalf("the document socket closed with a close frame of %d (its last read: %v), want none: the server dropping it", code, err)
			}
			// Do not count a parser error or a timed-out read as the server dropping the socket.
			if !dropped {
				t.Fatalf("the document socket did not end in a transport disconnect: last read: %v", err)
			}
			// The close is the cookie's: the broker was never asked, and the bearer beside the
			// cookie still resolves on the API of the same server.
			if asked := rig.broker.Count(); asked != 0 {
				t.Fatalf("the document socket's heartbeat asked the broker %d times, want 0", asked)
			}
			if whoami := rig.serve(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, authorization, "")); whoami.Code != http.StatusOK {
				t.Fatalf("the bearer beside the cookie no longer resolves on the API (status=%d body=%s), so the close says nothing of the cookie",
					whoami.Code, whoami.Body.String())
			}
		})
	}
}

// A document socket whose cookie still resolves stays open across its heartbeats, each of which
// re-checks that cookie: opened with the cookie alone, and opened with the shared bearer beside
// it, which the heartbeat never reads. The broker is never asked.
//
// Control: TestACookieDocumentSocketClosesThoughABearerRidesBesideIt, the same socket once its
// cookie's session has ended.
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

			// Four of the server's heartbeats, each of which re-checks the cookie: the heartbeat
			// armed after them proves the first three checks found it resolving, since a check that
			// had not would have closed the socket and armed no heartbeat after the next.
			driveHeartbeats(t, fake, opened.Add(heartbeat), 4, heartbeat, 1)
			peer.barrier(t)
			if asked := rig.broker.Count(); asked != 0 {
				t.Fatalf("the document socket's heartbeat asked the broker %d times, want 0", asked)
			}
		})
	}
}

// GET /ws/live keeps its own rule, which the document socket's does not change: it is admitted
// by whichever credential the request carries, a broker-issued token here with no cookie at all,
// and its heartbeat resolves that token again (callerStillResolves). The socket outlives several
// heartbeats while the broker holds the token live, and closes with 1008 once the broker stops
// holding it live and the answer the verifier remembered from the upgrade's introspection has run
// out (AffirmativeCacheTTL): at the first heartbeat at or past that answer's end, which asks the
// broker and hears the token is no longer live, while the heartbeats before it are answered from
// the remembered answer. The heartbeats and the remembered answer's life run on one fake the row
// moves a heartbeat at a time (newDocumentSocketTokenRig), and the order is read off it.
//
// Each heartbeat resolves the token: the verifier reads its clock first on every LiveUntil call
// (Verifier.known), and after each move the row waits for that heartbeat's read (verifierClock)
// before it moves on, so a heartbeat that skips a beat or keeps an answer of its own past one
// never makes the read the row waits for, and one that ticks on a clock of its own never arms the
// heartbeat the row moves to. While the broker holds the token live the socket is open, the
// heartbeat after the row's three armed (driveHeartbeats), and was sent nothing but heartbeats.
// The close is the heartbeat's at the remembered answer's end: the row holds the verifier's reads
// at that heartbeat (verifierClock.hold) until it has seen the heartbeat after it armed, which the
// server arms as it takes that heartbeat and takes only once the check one heartbeat short has
// found the token resolving; the socket is open then, so a verifier that drops the answer early
// fails, and it closes with 1008 once the reads are let go with the fake standing at that
// heartbeat, so a verifier that keeps the answer past its life, or a product that waits on the
// server's clock before it closes a refused socket, leaves it open there. The broker is asked once
// after the upgrade, by that heartbeat: the ones before it were answered from the remembered
// answer, and the one at its end asked the broker no more than once. The socket's pings and read
// deadline run on fakes no one moves (newDocumentSocketTokenRig), so no ping goes out and no pong
// the runner holds back ends the socket first.
func TestALiveSocketOpenedByABrokerTokenResolvesThatTokenOnEveryHeartbeat(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	caller := newBrokerCaller(t)
	const token = "a-token-holding-the-live-socket-open"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live", presentedHeaders(presented)).read()
	// The upgrade's introspection is remembered from the fake's moment, opened, until its life
	// ends.
	asked := rig.broker.Count()
	lapsed := opened.Add(ciphertoken.AffirmativeCacheTTL)

	// resolve moves the fake through the heartbeat at, once the socket has armed it, and waits for
	// that heartbeat's resolution of the token: a read of the verifier's clock past those made
	// before the move, when the fake stood short of at and the check before had made its one read.
	// It answers the heartbeat after at.
	resolve := func(at time.Time) time.Time {
		t.Helper()
		reads := rig.verifierClock.reads.Load()
		next := driveHeartbeats(t, fake, at, 1, heartbeat, 1)
		waitUntil(t, fmt.Sprintf("the heartbeat %s past the upgrade to resolve the token (a read of the verifier's clock)", at.Sub(opened)), func() bool {
			return rig.verifierClock.reads.Load() > reads
		})
		return next
	}

	// Three heartbeats while the broker holds the token live.
	next := opened.Add(heartbeat)
	for range 3 {
		next = resolve(next)
	}
	// The idle socket is open and was sent nothing but heartbeats meanwhile: every frame it was sent
	// is read here without a wait.
	client.sentNothingUnread(t, "a live socket whose token the broker holds live")

	// The broker stops holding the token live, and the heartbeats short of the remembered
	// answer's end are answered from it.
	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	for next.Before(lapsed) {
		next = resolve(next)
	}
	// next is the first heartbeat at or past that end. Its check waits at its first read of the
	// verifier's clock until the row lets it go, so the heartbeat after it, which the server arms as
	// it takes next, stays armed until then.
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

// openLiveSocket opens GET /ws/live on the rig's server with token under the DPoP scheme and a
// fresh proof of caller's key for the live socket's own target, and reads it.
func (rig *documentSocketTokenRig) openLiveSocket(t *testing.T, caller *brokerCaller, token string) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+liveSocketPattern,
		presentedHeaders(caller.presenting(t, http.MethodGet, liveSocketPattern, token, nil))).read()
}

// A document socket a broker-issued token opened is kept by the broker's answer alone
// (brokerTokenHeartbeat), never by its upgrade's proof, which the upgrade spent: a heartbeat that
// presented that proof again would be refused as the replay it is, and close a sound socket at its
// first heartbeat. Opened with the token alone and no cookie, the socket outlives three heartbeats,
// each of which asks the verifier (verifierClock counts each read of its clock, which every
// LiveUntil call makes first), and still answers its editor. The heartbeats are on the server's
// clock, a fake the row moves: the heartbeat armed after the fourth proves that the first three
// checks found the token still live (driveHeartbeats).
//
// Control: the heartbeat resolving the request's proof again (Verifier.Verify in place of
// LiveUntil in brokerTokenStillLive) closes the socket at its first heartbeat, which then arms no
// other, and the row fails at its wait for the second.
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

	driveHeartbeats(t, fake, opened.Add(heartbeat), 4, heartbeat, 1)
	peer.barrier(t)
	if asked := rig.verifierClock.reads.Load() - reads; asked < 3 {
		t.Fatalf("over three heartbeats the socket asked the verifier %d times, want once each: the heartbeat does not ask after the token", asked)
	}
}

// A token the broker revokes closes the document socket it opened at the first heartbeat at or
// past the end of the answer the verifier remembered from the upgrade's introspection
// (ciphertoken.AffirmativeCacheTTL), within a heartbeat of that end, as the live socket's
// revocation row reads it (TestALiveSocketOpenedByABrokerTokenResolvesThatTokenOnEveryHeartbeat):
// the heartbeats before that end are answered from the remembered answer, and the one at it asks
// the broker and hears the token is no longer live. The socket closes with no close frame, as a
// socket whose caller is refused does. The heartbeats and the remembered answer's life run on one
// fake the row moves a heartbeat at a time, and the order is read off it: after each move the row
// waits for that heartbeat's read of the verifier's clock (verifierClock), and it holds the reads
// of the heartbeat at the remembered answer's end (verifierClock.hold) until it has seen the
// heartbeat after it armed, so the socket is open then, and closes once the reads are let go with
// the fake standing at that heartbeat. The broker is asked once after the upgrade, by that
// heartbeat.
//
// Control: the heartbeat ignoring the broker's answer for a token keeps the socket open past the
// remembered answer's end, and the row fails at its wait for the close.
func TestADocumentSocketClosesWhenTheBrokerRevokesItsToken(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-the-broker-revokes"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	// The upgrade's introspection is remembered from the fake's moment, opened, until its life
	// ends.
	asked := rig.broker.Count()
	lapsed := opened.Add(ciphertoken.AffirmativeCacheTTL)

	// resolve moves the fake through the heartbeat at, once the socket has armed it, and waits for
	// that heartbeat's check of the token: a read of the verifier's clock past those made before the
	// move. It answers the heartbeat after at.
	resolve := func(at time.Time) time.Time {
		t.Helper()
		reads := rig.verifierClock.reads.Load()
		next := driveHeartbeats(t, fake, at, 1, heartbeat, 1)
		waitUntil(t, fmt.Sprintf("the heartbeat %s past the upgrade to ask after the token (a read of the verifier's clock)", at.Sub(opened)), func() bool {
			return rig.verifierClock.reads.Load() > reads
		})
		return next
	}

	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	next := opened.Add(heartbeat)
	for next.Before(lapsed) {
		next = resolve(next)
	}
	// next is the first heartbeat at or past the remembered answer's end. Its check waits at its
	// first read of the verifier's clock until the row lets it go, so the heartbeat after it, which
	// the server arms as it takes next, stays armed until then.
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
	// The heartbeat cancels the connection's context with no close code, so ygo drops the socket
	// without a close frame, which the peer can read as the end of the stream or as a reset.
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

// Both sockets ask one check of a broker-issued token on their heartbeats
// (server.brokerTokenHeartbeat), so a check a later change adds to it holds on the document socket
// as it does on GET /ws/live. The row stands that one check in, on the server register mounted,
// before the server takes a socket: the stand-in counts the requests of each socket it is asked
// about and answers what the real check answers (brokerTokenStillLive), until the row has it
// refuse. A live socket and a document socket, each opened with one token alone and no cookie,
// both ask the stand-in on their first heartbeat and outlive it; once it refuses, both close: the
// live socket with 1008, as a socket whose caller is refused does, and the document socket with no
// close frame. The heartbeats are on the server's clock, a fake the row moves once both sockets
// have armed each one: both arming the third proves both first checks returned.
//
// Control: the document socket's heartbeat calling a copy of the check (brokerTokenStillLive)
// rather than the one the live socket calls asks the stand-in nothing, and the row fails once
// both first checks have returned.
func TestBothSocketsAskOneBrokerTokenHeartbeatCheck(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake)
	rig.createSpec(t)
	var refusing atomic.Bool
	var liveAsked, documentAsked atomic.Int64
	rig.served.brokerTokenHeartbeat = func(r *http.Request) error {
		switch {
		case r.URL.Path == liveSocketPattern:
			liveAsked.Add(1)
		case strings.HasPrefix(r.URL.Path, "/ws/doc/"):
			documentAsked.Add(1)
		}
		if refusing.Load() {
			return errors.New("the stand-in for the broker-token check refuses the token")
		}
		return rig.served.brokerTokenStillLive(r)
	}
	caller := newBrokerCaller(t)
	const token = "a-token-holding-both-sockets-open"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	live := rig.openLiveSocket(t, caller, token)
	document := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))

	third := driveHeartbeats(t, fake, opened.Add(heartbeat), 2, heartbeat, 2)
	awaitArmedCountAt(t, fake, "both sockets' third heartbeat", third, 2)
	if liveAsked.Load() == 0 || documentAsked.Load() == 0 {
		t.Fatalf("on their first heartbeat the live socket asked the one broker-token check %d times and the document socket %d times, want each at least once: the two sockets do not ask one check",
			liveAsked.Load(), documentAsked.Load())
	}

	refusing.Store(true)
	fake.Set(third)
	if code, _ := live.closeCode(t); code != gws.ClosePolicyViolation {
		t.Fatalf("the live socket closed with %d once the one broker-token check refused, want %d", code, gws.ClosePolicyViolation)
	}
	testwait.Receive(t, "the document socket to close once the one broker-token check refused", document.connection().Ended)
	connection := document.connection()
	dropped, err := connection.DroppedWithoutCloseFrame()
	if code := connection.CloseFrame(); code != 0 {
		t.Fatalf("the document socket closed with a close frame of %d once the one broker-token check refused (its last read: %v), want none: the server dropping it", code, err)
	}
	if !dropped {
		t.Fatalf("the document socket did not end in a transport disconnect once the one broker-token check refused: last read: %v", err)
	}
}

// An emptied address bucket closes no token socket: the heartbeat asks the broker without spending
// the source address's introspection bucket (ciphertoken.Verifier.LiveUntil), so a stranger who
// empties the bucket of an address every client behind one load balancer shares closes no socket
// opened from it. The verifier's bucket holds one introspection, refilled one an hour of its
// clock. That clock counts the heartbeats of the server's clock, a fake the row moves: every read
// in one heartbeat gives the same time, and each heartbeat is ciphertoken.AffirmativeCacheTTL and
// a second past the one before, so no answer remembered at one heartbeat is still good at the
// next, each heartbeat asks the broker at least once (the second socket to check may take the
// first one's fresh answer), and the row's three heartbeats move that clock seconds, never an
// hour. A live socket and a document socket open with one live token; a live answer gives back
// what it took from the bucket (Verifier.known), so neither admission empties it. Then a token the
// broker does not hold live is presented from the same address, at the document socket's door: it
// is refused 401 BROKER_TOKEN_NOT_ACTIVE, and that refusal keeps the bucket's one introspection,
// so the bucket is empty. Both sockets stay open across three heartbeats, which ask the broker
// again, and then a fresh live token from the same address is refused 429
// BROKER_TOKEN_RATE_LIMITED: the bucket stayed empty while the heartbeats asked. Every request
// comes from the address the rig's server sees its sockets dial from.
//
// The row stands a counter in front of the heartbeat's check (brokerTokenStillLive), on the server
// register mounted, and moves the fake to a heartbeat only once both sockets have armed it and
// both checks of the heartbeat before it have found the token live. A socket arms its next
// heartbeat before it checks (driveHeartbeats), so a move made as soon as both had armed it could
// come while a check still ran; that check would then remember its answer at the next heartbeat's
// time, the next heartbeat would take that answer without asking the broker, and the count would
// fall short. Waiting for both checks keeps every read of one heartbeat at that heartbeat's time,
// so the count does not depend on how the two sockets' checks interleave.
//
// Control: the heartbeat spending the bucket finds it empty once the remembered answer has run
// out, both sockets close at their first heartbeat, and the row fails at its wait for both first
// checks to find the token live.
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
			return from.Add(beats * (ciphertoken.AffirmativeCacheTTL + time.Second))
		}
	}))
	rig.createSpec(t)
	// stillLive counts the sockets' heartbeat checks that found the token live.
	var stillLive atomic.Int64
	rig.served.brokerTokenHeartbeat = func(r *http.Request) error {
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

// A schema switch closes every document socket its process holds, whatever admitted it
// (docs.Service.CloseDocumentSockets): a socket a broker-issued token opened and one a sign-in
// cookie opened, on one room, both close with the schema switch's close code, on which the client
// reads the document again and connects again, where admission decides afresh.
//
// Control: CloseDocumentSockets passing over a token socket leaves it open, closes one socket, and
// the row fails on the count.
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

// A writable token socket on the spec of an issue Legion runs stays writable only while the
// spec-writer rule still lets its token write (documentSocketStillResolves): its heartbeat judges
// the rule again, and once the rule refuses, the socket closes with 4412
// (contracts.DocumentAdmissionRevokedCloseCode), on which the provider reconnects and the new
// upgrade is admitted read-only. The issue and its role holders are the spec-writer rig's
// (specWriterServer.tree, publishRoles), built on newBrokerTokenRig's server beside the rig's own
// (withBrokerTokenServer): R, labelled legion, whose architect and implementer are sessions of
// their own, and C, R's child, which a person then closes.
//
// The token of R's architect session opens R's spec read-write. Across two heartbeats the rule
// still passes it, and the socket's heartbeat reads the rule each time. Then R's architect row
// names another session, and the socket closes with 4412 at its first heartbeat after the change.
// The same token with a fresh proof opens R's spec again, read-only, and its edit is neither taken
// nor stored.
//
// On the same server, across the same heartbeats and one more after the change, four sockets the
// rule cannot close stay open, and their heartbeats read nothing of the rule, by the session and
// the issue of each read the traced pool runs (specWriterReads): the person's cookie socket on R's
// spec, which stays read-write and stores an edit after the change; the token socket of R's
// implementer session, which the rule opened read-only on R's spec; the architect's token socket
// on C's spec, which the rule lets write and the document service opens read-only because C is
// closed (docs.SocketCaller.Admitted); and a writable token socket on a project document that
// belongs to no issue. The heartbeats are on the server's clock, a fake the row moves once every
// open socket has armed each one: a socket that arms a heartbeat has returned from its check two
// heartbeats earlier with the socket open.
//
// Control: a heartbeat that leaves out the second step keeps the writable socket open and reads
// nothing of the rule, and the row fails once its first heartbeat has returned.
func TestAWritableTokenSocketClosesWhenTheSpecWriterRuleLaterRefusesIt(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, heartbeat, fake, withBrokerTokenServer)
	tree := (&specWriterServer{handler: rig.tokens.handler, database: rig.database, served: rig.tokens.served}).tree(t, specWriterRigShape{})
	tree.publishRoles(t)
	spec := tree.r.documents["spec.md"].id
	closedSpec := tree.c.documents["spec.md"].id
	if closed := dispatchRequest(t, rig.tokens.handler, http.MethodPatch, "/api/v1/issues/"+tree.c.key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("a person closes %s: status=%d body=%s", tree.c.key, closed.Code, closed.Body.String())
	}
	notes := uploadDocument(t, rig.tokens.handler, "/api/v1/projects/"+tree.project, "notes.md", "Notes that belong to no issue.\n").Artifact.ID
	// The documents were written through the broker rig's server, whose document service settles
	// them; the sockets below open on the rig's own server once nothing of them is left to settle.
	awaitSettled(t, rig.database, spec, closedSpec, notes)

	caller := newBrokerCaller(t)
	tokenOf := func(session string) string {
		value := "a-token-of-" + session
		answer := liveNamedToken(caller.jkt)
		answer.Session, answer.Projects = session, []string{tree.project}
		rig.broker.Says(value, answer)
		return value
	}
	architect := tokenOf(tree.rArchitect)
	writerOfNoIssue := "ses-a-writer-of-no-issue-" + strings.ToLower(tree.project)
	writable := rig.openDocument(t, spec, false, presentingAt(t, caller, spec, architect))
	person := rig.openDocument(t, spec, true, nil)
	implementer := rig.openDocument(t, spec, false, presentingAt(t, caller, spec, tokenOf(tree.rImplementer)))
	onClosedIssue := rig.openDocument(t, closedSpec, false, presentingAt(t, caller, closedSpec, architect))
	ofNoIssue := rig.openDocument(t, notes, false, presentingAt(t, caller, notes, tokenOf(writerOfNoIssue)))
	for _, socket := range []struct {
		name  string
		peer  *syncedPeer
		scope string
	}{
		{"the architect's token socket on R's spec", writable, "read-write"},
		{"the person's cookie socket on R's spec", person, "read-write"},
		{"the implementer's token socket on R's spec", implementer, "readonly"},
		{"the architect's token socket on the closed issue's spec", onClosedIssue, "readonly"},
		{"the token socket on a document of no issue", ofNoIssue, "read-write"},
	} {
		if scope := tokenMessageScope(t, socket.peer); scope != socket.scope {
			t.Fatalf("%s is answered %q, want %s", socket.name, scope, socket.scope)
		}
	}

	// Two heartbeats with the rule still passing the architect: every socket arming the third
	// proves every first check returned with its socket open, the writable socket's after it read
	// the rule.
	start := rig.specWriterReads.mark()
	ruled := judgedWrite{session: tree.rArchitect, issue: tree.r.key}
	third := driveHeartbeats(t, fake, opened.Add(heartbeat), 2, heartbeat, 5)
	awaitArmedCountAt(t, fake, "the five sockets' third heartbeat", third, 5)
	if _, answered := rig.specWriterReads.since(start, ruled); answered == 0 {
		t.Fatal("the writable socket's first heartbeat returned with the socket open having read nothing of the spec-writer rule: the heartbeat does not judge the rule again")
	}
	// The second heartbeat's check runs now. The architect moves once its read of the rule has
	// been answered, so the third heartbeat is the first to read the rule's new answer.
	testwait.Until(t, "the writable socket's second heartbeat's read of the spec-writer rule to be answered", func() (int, bool) {
		_, answered := rig.specWriterReads.since(start, ruled)
		return answered, answered >= 2
	})

	tree.publish(t, tree.r.key, []issueRoleHolder{
		{Role: "architect", Session: "ses-r-next-architect-" + strings.ToLower(tree.project)},
		{Role: "implementer", Session: tree.rImplementer},
	})
	fake.Set(third)
	testwait.Receive(t, "the writable socket to close at its first heartbeat after its session stopped being R's architect", writable.connection().Ended)
	if code := writable.connection().CloseCode(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the writable socket closed with %d once the spec-writer rule refused its token, want %d, on which the provider reconnects",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}

	// One more heartbeat: the four other sockets arming the fifth proves that each check they made
	// after the change returned with the socket open.
	fourth := third.Add(heartbeat)
	awaitArmedCountAt(t, fake, "the four other sockets' fourth heartbeat", fourth, 4)
	fake.Set(fourth)
	awaitArmedCountAt(t, fake, "the four other sockets' fifth heartbeat", fourth.Add(heartbeat), 4)
	started, _ := rig.specWriterReads.since(start, ruled)
	for _, read := range started {
		switch {
		case read.session == tree.rImplementer, read.session == writerOfNoIssue, read.session == documentSocketPerson,
			read == (judgedWrite{session: tree.rArchitect, issue: tree.c.key}):
			t.Errorf("a heartbeat read the spec-writer rule for session %s on %s: a socket the rule cannot close later reads nothing of it", read.session, read.issue)
		}
	}
	requireEditStored(t, rig.database, person, spec, "Typed by the person once R's architect moved.")
	for _, open := range []*syncedPeer{implementer, onClosedIssue, ofNoIssue} {
		open.barrier(t)
	}

	reopened := rig.openDocument(t, spec, false, presentingAt(t, caller, spec, architect))
	if scope := tokenMessageScope(t, reopened); scope != "readonly" {
		t.Fatalf("the former architect's token reconnecting to R's spec is answered %q, want readonly", scope)
	}
	requireEditDropped(t, rig.database, reopened, spec, fmt.Sprintf("Typed under %s's token once it stopped being R's architect.", tree.rArchitect))
}
