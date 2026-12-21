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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// documentSocketTokenRig is a server whose people sign in with a session cookie, as
// newCookieServerOn's do, and whose agents present tokens the secrets broker issued, as
// newBrokerTokenRig's do: the one server where a request can carry both, a cookie and a token
// beside it. The API and the document service share one cookie identity, as cmd/dispatch hands
// them one.
type documentSocketTokenRig struct {
	// broker is the stub secrets broker the verifier asks: it answers what a test says a token is.
	broker *ciphertokentest.StubBroker
	// verifier is the broker-token check this server decides tokens with (Deps.BrokerTokens).
	verifier *ciphertoken.Verifier
	sessions *peoplestore.PgSessionStore
	// logins is the API's Identity: the cookie identity the document service shares, counting
	// the lookups made through it (countedLogins).
	logins *countedLogins
	// verifierClock is the verifier's clock (Options.Now): the server's fake, read through a
	// stand-in that counts the reads and can hold them (verifierClock).
	verifierClock *verifierClock
	cookie        *http.Cookie
	// api is the server's mux, which createSpec's requests reach as the signed-in person's.
	api     http.Handler
	served  *server
	server  *httptest.Server
	sockets *servedSockets
	// artifactID is the spec's document, once createSpec has made it.
	artifactID string
}

// documentSocketPerson is the person signed in on a documentSocketTokenRig.
const documentSocketPerson = "alice@d.example"

// newDocumentSocketTokenRig signs documentSocketPerson in with a session cookie on a server whose
// sockets resolve their caller every check (Deps.CredentialCheck). The verifier is built as
// newBrokerTokenRig builds its own (stubBrokerTokens), so it is the one every broker-token test
// drives: a stub broker, the replay table on this rig's database, and the switches cmd/dispatch
// sets on it. The rig builds that one server only, where newBrokerTokenRig would build a second
// that no row sends a request. The server's checks (Deps.Clock) and the verifier's remembered
// answers (Options.Now, through verifierClock) both run on fake, which a row moves a check at a
// time (driveHeartbeats). The cookie identity keeps no identity cache, so each check reads the
// session. A live socket's pings (Deps.LiveSocketPingClock) and read deadline
// (Deps.LiveSocketClock) run on fakes no one moves, so no ping goes out and no pong the runner
// holds back ends one: the checks the rows move through are the server's clock's alone. Each of
// verifierOptions is applied to the verifier's options after the clock, for a row that needs a
// bucket it can reach (Options.AddressLimit).
func newDocumentSocketTokenRig(t *testing.T, check time.Duration, fake *clocktest.Fake, verifierOptions ...func(*ciphertoken.Options)) *documentSocketTokenRig {
	t.Helper()
	ctx := context.Background()
	rig := &documentSocketTokenRig{verifierClock: &verifierClock{fake: fake}, broker: ciphertokentest.NewStubBroker(t)}
	database := storetest.Open(t)
	options := append([]func(*ciphertoken.Options){func(options *ciphertoken.Options) { options.Now = rig.verifierClock.now }}, verifierOptions...)
	rig.verifier = stubBrokerTokens(t, rig.broker, options...)(database)
	rig.sessions = peoplestore.NewPgSessionStore(database.Pool)
	person := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: rig.sessions}
	rig.logins = &countedLogins{Identity: person}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: person, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: rig.logins, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: documents, Events: broker,
		BrokerTokens: rig.verifier, CredentialCheck: check, Clock: fake,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = clocktest.Held()
	deps.LiveSocketPingClock = clocktest.Held()
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	rig.served = served
	rig.api = mux
	rig.sockets = &servedSockets{finished: make(map[string]chan struct{})}
	rig.server = httptest.NewServer(rig.sockets.serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.server.Close)

	// A session cookie is issued at sign-in, and a sign-in records the person.
	seedPeople(t, database, documentSocketPerson)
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

// countedLogins is an Identity that counts the lookups made through it: those that start
// (looked), those that return with the caller resolved (resolved) or refused (refused), and those
// that start once the test has said the caller ended (end). On the rigs that take it it is the
// API's Identity, whose only caller once the setup's requests have answered is a socket's
// heartbeat: the document socket's signInStillReadsRoom, and the live socket's callerStillResolves
// for a caller with no bearer. A lookup counts as after the end when it starts after end, so one
// already under way when the caller ended, which may find them either way, is not counted.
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

// verifierClock is a stand-in clock wrapping a test's fake (used as the broker-token verifier's
// Options.Now on a documentSocketTokenRig and as the identity cache's clock in
// credential_check_test.go) that counts reads of Now and can hold them from a given moment on.
// Every LiveKeptUntil call reads it first (Verifier.known), as does every cache lookup that finds an
// entry, so a row can observe the server between a check's start and its answer.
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

// openDocument opens the spec's document socket (createSpec) as the dashboard's editor does, with
// the person's cookie and every header of beside on the upgrade, and closes it when the test ends.
func (rig *documentSocketTokenRig) openDocument(t *testing.T, beside http.Header) *syncedPeer {
	t.Helper()
	headers := beside.Clone()
	if headers == nil {
		headers = http.Header{}
	}
	headers.Set("Cookie", rig.cookie.Name+"="+rig.cookie.Value)
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID, sockets: rig.sockets,
		headers: headers, artifactID: rig.artifactID, doc: crdt.New(),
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

// driveHeartbeats moves fake through n of the server's credential checks from first, each one
// check after the one before, waiting before each move for every one of the sockets open to have
// armed it there, and answers the check after them once one is armed. The server arms its next
// check before it resolves its caller again and receives that check only once the one before has
// returned, so each check seen armed proves every check two or more before it found the caller
// still resolving.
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

// checkedThrough moves fake through n heartbeats of the sockets open, as driveHeartbeats does, and
// waits until every one of those sockets' checks of each of the n heartbeats has returned, by the
// server's count of finished checks (server.heartbeatChecks). driveHeartbeats returns once one
// socket has armed the heartbeat after them, and a socket arms it before it checks the last one, so
// a check of the last heartbeat may still be running then: a row that changes what the check reads
// right after would have that check read the change and close its socket a heartbeat early. The
// count is read before the first move, so the row calls it with no check running, before any
// heartbeat has fired.
func checkedThrough(t *testing.T, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	checked := served.heartbeatChecks.Load()
	next := driveHeartbeats(t, fake, first, n, every, sockets)
	waitUntil(t, fmt.Sprintf("the %d sockets' checks of the %d heartbeats the row moved through to return", sockets, n), func() bool {
		return served.heartbeatChecks.Load() >= checked+int64(n*sockets)
	})
	return next
}

// The document socket admits its caller by the sign-in cookie alone (docs.Service.requestActor),
// so its heartbeat re-checks that cookie and nothing the request carries beside it
// (signInStillReadsRoom). A token sent beside the cookie admitted nothing, and the broker holding
// it live must not keep the socket open once the cookie's session has ended: not a read-only
// token, which may read a document through the API's reads and never through this socket, and
// not a token that writes, which is its session's credential and still not what opened this
// socket. The socket stays open while the cookie resolves, with the token beside it, and closes
// at the first heartbeat after the session's end, while the broker still holds the token live and
// has not once been asked about it. The heartbeats are on the server's clock, a fake the row moves
// one heartbeat at a time, and the order is read off it and off the heartbeat's lookups of the
// cookie (countedLogins): each of the four heartbeats the row moves through while the cookie
// resolves looks it up and finds it (resolvedThrough), so a heartbeat that asks every second tick
// or keeps an answer it stored fails; the socket is open after the sign-out with the fake standing
// at the last of them, so the close comes at no earlier heartbeat; and it closes once the fake
// reaches the heartbeat after, whose lookup is the one lookup that started once the session had
// ended (closesAtTheNextLookup), so the close is that heartbeat's and no lookup found the ended
// session still resolving, as one served from a cache of the session's state would. A product
// that waits on the server's clock before it closes a refused socket never closes it while the
// fake stands there.
func TestADocumentSocketClosesOnceItsCookieEndsThoughALiveTokenRidesBesideIt(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	for _, beside := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
	}{
		{"a read-only token", readOnlyToken},
		{"a token that writes", liveNamedToken},
	} {
		t.Run(beside.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newDocumentSocketTokenRig(t, heartbeat, fake)
			rig.createSpec(t)
			caller := newBrokerCaller(t)
			const token = "a-token-sent-beside-the-cookie"
			rig.broker.Says(token, beside.answer(caller.jkt))
			presented := caller.presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, token, nil)
			peer := rig.openDocument(t, presentedHeaders(presented))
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
						beside.name+" the broker holds live rides beside it", peer.connection().Ended)
				})
			// Five heartbeats ran, the four the row moved through and the one after the sign-out,
			// and each looks the cookie up.
			if lookups := rig.logins.looked.Load() - looked; lookups < 5 {
				t.Fatalf("the socket's checks looked the cookie up %d times over five checks, want once each: it asks less often than CredentialCheck", lookups)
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
			// The close is the cookie's: nothing asked the broker about the token, and the
			// broker holds it live still.
			if asked := rig.broker.Count(); asked != 0 {
				t.Fatalf("the document socket's heartbeat asked the broker %d times about a token it was not admitted by, want 0", asked)
			}
			if _, _, err := rig.verifier.LiveUntil(context.Background(), presented); err != nil {
				t.Fatalf("the token beside the cookie no longer resolves (%v), so the close says nothing of the cookie", err)
			}
		})
	}
}

// A document socket whose cookie still resolves stays open across its heartbeats, each of which
// re-checks that cookie: opened with the cookie alone, and opened with a token beside it that the
// broker does not hold live at all, which the heartbeat never reads and the broker is never asked
// about.
func TestADocumentSocketOutlivesItsHeartbeatsWhileItsCookieResolves(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	for _, beside := range []struct {
		name    string
		headers func(*testing.T, *documentSocketTokenRig) http.Header
	}{
		{"the cookie alone", func(*testing.T, *documentSocketTokenRig) http.Header { return nil }},
		{"the cookie beside a token the broker does not hold live", func(t *testing.T, rig *documentSocketTokenRig) http.Header {
			return presentedHeaders(newBrokerCaller(t).presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, "a-token-the-broker-never-issued", nil))
		}},
	} {
		t.Run(beside.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newDocumentSocketTokenRig(t, heartbeat, fake)
			rig.createSpec(t)
			peer := rig.openDocument(t, beside.headers(t, rig))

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
// out (the introspection's send plus the validity the answer names): at the first heartbeat at or
// past that answer's end, which asks the broker and hears the token is no longer live, while the
// heartbeats before it are answered from the remembered answer. The heartbeats and the remembered
// answer's life run on one fake the row moves a heartbeat at a time (newDocumentSocketTokenRig),
// and the order is read off it.
//
// Each heartbeat resolves the token: the verifier reads its clock first on every LiveKeptUntil call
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
	answer := liveNamedToken(caller.jkt)
	rig.broker.Says(token, answer)
	presented := caller.presenting(t, http.MethodGet, "/ws/live", token, nil)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(rig.server.URL, "http")+"/ws/live", presentedHeaders(presented)).read()
	// The upgrade's introspection is sent at the fake's moment, opened, and its answer is
	// remembered until its validity from then ends.
	asked := rig.broker.Count()
	lapsed := opened.Add(time.Duration(*answer.ValidFor) * time.Second)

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
