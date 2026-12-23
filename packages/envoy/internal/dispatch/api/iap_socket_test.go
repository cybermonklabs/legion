package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const iapSocketAudience = "/projects/123456789012/global/backendServices/9876543210"

type iapSocketKeys struct {
	keys     *oidctest.Issuer
	signing  *oidctest.Key
	identity identity.IAPIdentity
	clock    clock.Clock
}

func newIAPSocketKeys(t *testing.T, database *store.Store, judged clock.Clock) iapSocketKeys {
	t.Helper()
	keys := oidctest.New(t)
	signing := oidctest.NewES256Key(t, "iap-key")
	keys.Publish(signing)
	return iapSocketKeys{keys: keys, signing: signing, clock: judged, identity: identity.IAPIdentity{
		Verifier: oidc.NewIAPVerifierOn(iapSocketAudience, oidc.NewKeysAt(keys.URL()+"/keys", oidc.WithWaitArm(testwait.BoundArm(t))), judged),
		Rule:     identity.DomainRule{Domain: "example.com"},
		People:   peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil),
	}}
}

func (k iapSocketKeys) assertion(t *testing.T, exp time.Time) http.Header {
	t.Helper()
	header := http.Header{}
	header.Set(identity.IAPAssertionHeader, k.keys.Mint(t, k.signing, map[string]any{
		"iss": oidc.IAPIssuer, "aud": iapSocketAudience, "sub": "accounts.google.com:118000000000000000001",
		"email": "a.person@example.com", "hd": "example.com",
		"iat": k.clock.Now().Add(-10 * time.Minute).Unix(), "exp": exp.Unix(),
	}))
	return header
}

func (k iapSocketKeys) expiring(t *testing.T, lifetime time.Duration) http.Header {
	t.Helper()
	exp := k.clock.Now().Add(-oidc.IAPClockSkew + lifetime).Truncate(time.Second).Add(time.Second)
	return k.assertion(t, exp)
}

func (k iapSocketKeys) pastExpiry(t *testing.T, header http.Header) time.Time {
	t.Helper()
	claims, err := k.identity.Verifier.Verify(testwait.Context(t), header.Get(identity.IAPAssertionHeader))
	if err != nil {
		t.Fatalf("the verifier refused the assertion whose expiry the row reads: %v", err)
	}
	return claims.Expiry.Add(oidc.IAPClockSkew + time.Second)
}

// IAP signs an assertion for every request and Google gives one at most ten minutes, but a live
// socket's credential check re-checks the assertion its upgrade carried. Once that assertion
// expires the socket is rotated, not cut: it closes with 4001, the close the page answers by
// reopening at once, and never with the 1008 that says its person is gone. The reopened socket
// carries a fresh assertion, which is judged again: the expired one opens nothing, and a fresh one
// opens a socket. The control, the same person on a nine-minute assertion, stays open throughout.
//
// The checks are the server's, on its clock (whileCallerResolves), a fake the row moves to each
// one. The assertion's expiry is the IAP verifier's, judged on a fake of its own
// (oidc.NewIAPVerifierOn) that stands still while the sockets open, so no upgrade comes after the
// short assertion expired however slow the machine is. The row moves that fake a second past the
// short assertion's exp, read from the assertion itself (pastExpiry), and the skew, before it moves
// the checks' fake to the check that re-checks it, and no wall clock decides when the
// assertion expires. The sockets' read deadlines run on a fake no one moves (liveSocketClock), so
// no pong the runner holds back ends a socket.
func TestALiveSocketBehindIAPRotatesWhenItsUpgradesAssertionExpires(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	judged := clocktest.New(time.Now())
	iap := newIAPSocketKeys(t, database, judged)
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, credentialCheck: check, identity: iap.identity, clock: fake, liveSocketClock: clocktest.Held(),
	}, nil)

	const lifetime = 2 * time.Second
	expiring := iap.expiring(t, lifetime)
	short := rig.dialBuild(t, "dev", expiring)
	long := rig.dialBuild(t, "dev", iap.assertion(t, judged.Now().Add(9*time.Minute)))

	judged.Set(iap.pastExpiry(t, expiring))
	next := driveHeartbeats(t, fake, opened.Add(check), 1, check, 2)
	closed := short.closeError(t)
	if closed.Code != contracts.LiveSocketMaxAgeClose || closed.Text != liveSocketCredentialExpiredReason {
		t.Fatalf("the socket whose upgrade's assertion expired closed with %d %q, want %d %q, which a page answers by reopening at once",
			closed.Code, closed.Text, contracts.LiveSocketMaxAgeClose, liveSocketCredentialExpiredReason)
	}
	driveHeartbeats(t, fake, next, 3, check, 1)
	select {
	case <-long.ended:
		t.Fatalf("control: the socket on a nine-minute assertion ended: %v", long.err)
	default:
	}
	if status := rig.refusedBuild(t, "dev", expiring); status != http.StatusUnauthorized {
		t.Fatalf("a reopen that carried the expired assertion again was refused %d, want 401", status)
	}
	reopened := rig.dialBuild(t, "dev", iap.assertion(t, judged.Now().Add(9*time.Minute)))
	reopened.send(t, LiveUnsubscribe{Type: "unsubscribe"})
	reopened.refusal(t, "", "INVALID_FRAME")
}

type switchedIdentity struct {
	current atomic.Pointer[identity.IAPIdentity]
}

func newSwitchedIdentity(initial identity.IAPIdentity) *switchedIdentity {
	switched := &switchedIdentity{}
	switched.swap(initial)
	return switched
}

func (s *switchedIdentity) Login(r *http.Request) (string, error) { return s.current.Load().Login(r) }

func (s *switchedIdentity) swap(next identity.IAPIdentity) { s.current.Store(&next) }

type iapChange struct {
	name  string
	apply func(t *testing.T, iap iapSocketKeys) identity.IAPIdentity
}

var iapChanges = []iapChange{
	{"IAP's key withdrawn", func(t *testing.T, iap iapSocketKeys) identity.IAPIdentity {
		rotated := oidctest.New(t)
		rotated.Publish(oidctest.NewES256Key(t, iap.signing.KeyID()))
		changed := iap.identity
		changed.Verifier = oidc.NewIAPVerifierOn(iapSocketAudience, oidc.NewKeysAt(rotated.URL()+"/keys", oidc.WithWaitArm(testwait.BoundArm(t))), iap.clock)
		return changed
	}},
	{"the person no longer admitted", func(t *testing.T, iap iapSocketKeys) identity.IAPIdentity {
		changed := iap.identity
		changed.Rule = identity.DomainRule{Domain: "other.example"}
		return changed
	}},
}

// An assertion that has expired AND that IAP's keys no longer verify, or whose person is no longer
// admitted, is wrong, not merely old: the heartbeat that meets it closes the live socket with 1008,
// the close that says its caller no longer resolves, never the 4001 rotation, and the reopen with a
// fresh assertion is judged again and refused. As in
// TestALiveSocketBehindIAPRotatesWhenItsUpgradesAssertionExpires, the heartbeats are on the
// server's clock and the assertion's expiry on the verifier's, two fakes the row moves: the
// verifier's a second past the assertion's exp and the skew (pastExpiry), with the world changed,
// before the heartbeats' to the first heartbeat, which meets both. No wall clock decides whether
// the upgrade came in time or when the assertion expired.
func TestALiveSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong(t *testing.T) {
	t.Parallel()
	for _, change := range iapChanges {
		t.Run(change.name, func(t *testing.T) {
			database := storetest.Open(t)
			judged := clocktest.New(time.Now())
			iap := newIAPSocketKeys(t, database, judged)
			switched := newSwitchedIdentity(iap.identity)
			const check = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newLiveSocketRig(t, testServerOptions{
				store: database, credentialCheck: check, identity: switched, clock: fake, liveSocketClock: clocktest.Held(),
			}, nil)
			// A withdrawn key's verifier reads its key set first at the socket's check, and the
			// test's arm lets that read run to the test's give-up (testwait.BoundArm), past oidc's
			// fetch bound. The server's own bound on a check (defaultSocketCheckBound, on the real
			// clock) would end a slow read first and close the socket for a reopen, so this bound
			// runs to the test binary's deadline, past the give-up (runLeft).
			rig.served.socketCheckBound = runLeft(t)
			expiring := iap.expiring(t, time.Second)
			socket := rig.dialBuild(t, "dev", expiring)
			judged.Set(iap.pastExpiry(t, expiring))
			switched.swap(change.apply(t, iap))
			first := opened.Add(check)
			fake.AwaitArmedAt(t, "the socket's first check", first)
			fake.Set(first)
			if closed := socket.closeError(t); closed.Code != gws.ClosePolicyViolation {
				t.Fatalf("the socket whose upgrade's assertion expired, %s, closed with %d %q, want %d: it is refused, not rotated",
					change.name, closed.Code, closed.Text, gws.ClosePolicyViolation)
			}
			if status := rig.refusedBuild(t, "dev", iap.assertion(t, judged.Now().Add(9*time.Minute))); status != http.StatusUnauthorized {
				t.Fatalf("%s: a reopen with a fresh assertion was answered %d, want 401", change.name, status)
			}
		})
	}
}

type iapDocumentRig struct {
	iap        iapSocketKeys
	switched   *switchedIdentity
	server     *httptest.Server
	sockets    *servedSockets
	documents  *servedDocuments
	database   *store.Store
	artifactID string
	check      time.Duration
	// served is the server register mounted, whose socketCheckBound a row sets before it opens a
	// socket.
	served *server
}

type servedDocuments struct {
	*docs.Service
	mu    sync.Mutex
	first context.Context
	count int
}

func (d *servedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.record(r)
	d.Service.ServeHTTP(w, r)
}

func (d *servedDocuments) record(r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.first == nil {
		d.first = r.Context()
	}
	d.count++
}

func (d *servedDocuments) served(t *testing.T) context.Context {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.first == nil {
		t.Fatal("the document service has served no socket")
	}
	return d.first
}

func (d *servedDocuments) handed() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count
}

func newIAPDocumentRig(t *testing.T, check time.Duration, clk, judged clock.Clock) *iapDocumentRig {
	t.Helper()
	database := storetest.Open(t)
	rig := &iapDocumentRig{iap: newIAPSocketKeys(t, database, judged), check: check, database: database}
	rig.switched = newSwitchedIdentity(rig.iap.identity)
	broker := events.NewBroker()
	giveUp := clock.DeadlineAt(testwait.GiveUpAt(t))
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Identity: rig.switched, Clock: clocktest.New(time.Now()),
		PeerWriteDeadline: giveUp, CloseFrameDeadline: giveUp,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	rig.documents = &servedDocuments{Service: documents}
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: rig.switched, AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL: testServerURL, Docs: rig.documents, Events: broker, CredentialCheck: check, Clock: clk,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	rig.served = register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, rig.served) })
	rig.sockets = &servedSockets{finished: make(map[string]chan struct{})}
	rig.server = httptest.NewServer(rig.sockets.serve(mux.ServeHTTP))
	testcleanup.Add(t, rig.server.Close)

	viaIAP := func(method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		for name, values := range rig.iap.assertion(t, rig.iap.clock.Now().Add(9*time.Minute)) {
			request.Header[name] = values
		}
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	if response := viaIAP(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := viaIAP(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Live document", "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	rig.artifactID = decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
	return rig
}

func (rig *iapDocumentRig) openDocument(t *testing.T, headers http.Header) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID, sockets: rig.sockets,
		headers: headers, artifactID: rig.artifactID, doc: crdt.New(),
	}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	return peer
}

// The document socket's credential check re-checks the assertion its upgrade carried too, and once
// that assertion expires the socket closes with the document socket's own reopen code, 4412, on which
// the provider reconnects and the reconnect is admitted again on a fresh assertion; never the
// silent drop that ends a socket whose person no longer resolves. The control, a nine-minute
// assertion, keeps its socket open and answering its editor. The checks are on the server's
// clock, a fake the row moves, and the assertion's expiry on a fake of the IAP verifier's own,
// which the row moves a second past the short assertion's exp and skew (pastExpiry) before the
// check that re-checks it, as in
// TestALiveSocketBehindIAPRotatesWhenItsUpgradesAssertionExpires.
func TestADocumentSocketBehindIAPReopensWhenItsUpgradesAssertionExpires(t *testing.T) {
	t.Parallel()
	ended := iapDocumentEnd(t)
	short, long, rig := ended.short, ended.long, ended.rig
	awaitDocumentSocketEnded(t, short)
	driveHeartbeats(t, ended.fake, ended.next, 3, rig.check, 1)
	select {
	case <-long.connection().Ended:
		t.Fatalf("control: the document socket on a nine-minute assertion ended with %d", long.connection().CloseCode())
	default:
	}
	long.barrier(t)
	rig.openDocument(t, rig.iap.assertion(t, rig.iap.clock.Now().Add(9*time.Minute))).barrier(t)
}

// The document socket's side of the same rule: an expired assertion that IAP's keys no longer
// verify, or whose person is no longer admitted, ends the socket as any refusal does, with no close
// frame, never the 4412 on which the provider reconnects as after a rotation.
// Both end of stream and reset can drop a socket without a frame.
// The test reads the frame the peer received (CloseFrame), not gorilla's status for the drop.
//
// The test moves the verifier's fake a second past the assertion's exp and skew (pastExpiry).
// It changes what the verifier accepts before it moves the check's clock, as
// TestALiveSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong does.
func TestADocumentSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong(t *testing.T) {
	t.Parallel()
	for _, change := range iapChanges {
		t.Run(change.name, func(t *testing.T) {
			const check = time.Second
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			judged := clocktest.New(time.Now())
			rig := newIAPDocumentRig(t, check, fake, judged)
			// As in TestALiveSocketBehindIAPClosesWhenItsExpiredAssertionIsAlsoWrong, the socket's
			// check reads the withdrawn key's set, which the arm lets wait past the server's own
			// bound on a check; at that bound the document socket would close with its reopen code.
			rig.served.socketCheckBound = runLeft(t)
			expiring := rig.iap.expiring(t, 2*time.Second)
			peer := rig.openDocument(t, expiring)
			judged.Set(rig.iap.pastExpiry(t, expiring))
			rig.switched.swap(change.apply(t, rig.iap))
			first := opened.Add(check)
			fake.AwaitArmedAt(t, "the document socket's first check", first)
			fake.Set(first)
			testwait.Receive(t, fmt.Sprintf("the document socket whose upgrade's assertion expired, %s, to close", change.name), peer.connection().Ended)
			connection := peer.connection()
			dropped, err := connection.DroppedWithoutCloseFrame()
			if code := connection.CloseFrame(); code != 0 {
				t.Fatalf("the document socket whose upgrade's assertion expired, %s, closed with a close frame of %d (its last read: %v), want none: it is refused, not rotated",
					change.name, code, err)
			}
			if !dropped {
				t.Fatalf("the document socket whose upgrade's assertion expired, %s, did not end in a transport disconnect: last read: %v",
					change.name, err)
			}
		})
	}
}

// A socket whose person no longer resolves is still cut as before, whatever identity it runs
// under: only the credential's own expiry (identity.ErrCredentialExpired) is a rotation. The
// check that asks is the server's, at production's one second on its clock (CredentialCheck), a
// fake the row moves to that check once the socket has armed it; the socket's handler serves until
// the refusal ends its request, so it runs on a goroutine of its own.
func TestOnlyAnExpiredCredentialRotatesASocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"an expired IAP assertion", identity.ErrCredentialExpired, errCredentialExpired},
		{"no identity", identity.ErrNoIdentity, context.Canceled},
		{"the sign-in issuer down", identity.ErrSignInUnavailable, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			_, _, deps := newTestServer(t, testServerOptions{clock: fake})
			served := directServer(deps)
			cause := make(chan error, 1)
			handler := served.whileCallerResolves(func(*http.Request) error { return tc.err }, nil, func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				cause <- context.Cause(r.Context())
			})
			go handler(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws/live", nil))
			first := opened.Add(deps.CredentialCheck)
			fake.AwaitArmedAt(t, "the socket's first check", first)
			fake.Set(first)
			if got := testwait.Receive(t, "the check's refusal to end the socket's request, with its cause", cause); !errors.Is(got, tc.want) {
				t.Fatalf("the check's refusal %v cancelled the socket with %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

const poolMarkSocketPath = "/ws/doc/1d1d1d1d-0000-4000-8000-000000000001"

// A socket's check of its caller runs on a pool mark of its own (poolguard.ForConcurrentWorker),
// never the request's. The document socket's checks run inside trackTransactions, so the request
// they copy carries the mark of the goroutine that admits and serves the socket, which may hold a
// pooled connection while a check reads: a shared mark would refuse the check's read
// (poolguard.ErrNestedAcquire), close a sound socket, and let either goroutine's release clear the
// other's hold. The row holds a connection on the request's mark (poolguard.HoldsConnection) and
// moves the server's fake clock to the first check, which reads whether its own context's mark
// holds a connection (poolguard.Check), which must answer nil.
//
// Control: the check's context built with poolguard.WithTransactionTracking, which keeps the
// request's mark, answers poolguard.ErrNestedAcquire, and the row fails.
// If this test fails because it is brittle, delete it.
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
	fake.AwaitArmedAt(t, "the socket's first check", first)
	fake.Set(first)
	if err := testwait.Receive(t, "the check to read its own pool mark", checked); err != nil {
		t.Fatalf("the check found its pool mark holding a connection (%v) while the request's mark held one: it shares the request's mark", err)
	}
}

type iapDocumentEnded struct {
	short, long *syncedPeer
	rig         *iapDocumentRig
	fake        *clocktest.Fake
	next        time.Time
}

func iapDocumentEnd(t *testing.T) iapDocumentEnded {
	t.Helper()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	judged := clocktest.New(time.Now())
	rig := newIAPDocumentRig(t, time.Second, fake, judged)
	expiring := rig.iap.expiring(t, 3*time.Second)
	short := rig.openDocument(t, expiring)
	ended := rig.documents.served(t)
	long := rig.openDocument(t, rig.iap.assertion(t, judged.Now().Add(9*time.Minute)))
	judged.Set(rig.iap.pastExpiry(t, expiring))
	next := driveHeartbeats(t, fake, opened.Add(rig.check), 1, rig.check, 2)
	testwait.Receive(t, "the API's end of the request of the document socket whose upgrade's assertion expired", ended.Done())
	if cause := context.Cause(ended); !errors.Is(cause, errCredentialExpired) {
		t.Fatalf("the request of the document socket whose upgrade's assertion expired ended with %v, want the API's %v", cause, errCredentialExpired)
	}
	return iapDocumentEnded{short: short, long: long, rig: rig, fake: fake, next: next}
}

func awaitDocumentSocketEnded(t *testing.T, peer *syncedPeer) {
	t.Helper()
	testwait.Receive(t, "the end of the document socket whose upgrade's assertion expired", peer.connection().Ended)
	if code := peer.connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the document socket whose upgrade's assertion expired ended with close frame %d (0 for none), want %d, on which the provider reconnects",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}

// From the end of a document socket's request on - here the API's, when the assertion its upgrade
// carried expires - the socket carries no room update, however late the document server acts on
// the end (docs/socket_end.go). The row runs behind the API's real mount, so the end reaches the
// document service through every layer production puts between them. An edit made on the other
// socket once short's request has ended must not reach short's page: its document never holds that
// edit's mark, though the room does. The barrier is the control: it returns only once the room
// holds long's edit. The edit is made after the test has seen the end.
func TestADocumentSocketWhoseAssertionExpiredGetsNoRoomUpdateAfterItsEnd(t *testing.T) {
	t.Parallel()
	ended := iapDocumentEnd(t)
	short, long := ended.short, ended.long
	mark := "afterend" + uuid.NewString()
	long.appendParagraph(t, mark)
	long.barrier(t)
	awaitDocumentSocketEnded(t, short)
	short.assertTextLacks(t, mark)
}
