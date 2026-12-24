package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *privateDocumentRig) sayToken(token, person string, projects ...string) string {
	return rig.sayTokenValidFor(0, token, person, projects...)
}

func (rig *privateDocumentRig) sayTokenValidFor(validFor time.Duration, token, person string, projects ...string) string {
	answer := personScopedTokenAnswer(rig.caller.jkt)
	if len(projects) > 0 {
		answer = liveNamedToken(rig.caller.jkt)
		answer.Projects = projects
	}
	if validFor != 0 {
		answer.ValidFor = new(int64(validFor / time.Second))
	}
	answer.Session, answer.Person = "ses_"+strings.ReplaceAll(token, "-", ""), person
	rig.broker.Says(token, answer)
	return token
}

func openRigRoom(t *testing.T, server *httptest.Server, room string, header http.Header, who string) *docstest.Peer {
	t.Helper()
	version := strconv.Itoa(pmdoc.SchemaVersion())
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version, header, room, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate %s's socket of %s: %v", who, room, err)
	}
	return peer
}

func requireRoomOpen(t *testing.T, what string, peer *docstest.Peer) {
	t.Helper()
	select {
	case <-peer.Ended:
		t.Fatalf("%s has ended (%s), want it open", what, peer.Ending())
	default:
	}
}

func awaitRoomDropped(t *testing.T, what string, peer *docstest.Peer) {
	t.Helper()
	testwait.Receive(t, what+" to close", peer.Ended)
	dropped, err := peer.DroppedWithoutCloseFrame()
	if code := peer.CloseFrame(); code != 0 || !dropped {
		t.Errorf("%s closed with a close frame of %d (its last read: %v), want none: the server dropping it", what, code, err)
	}
}

func TestADocumentSocketReadsWhatItsTokenSeesNotItsPersonsBrowser(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	hidden := rig.private.document
	listsNothing := rig.sayToken("listed-lists-nothing", listedPerson)
	listsPrivate := rig.sayToken("listed-lists-the-private-project", listedPerson, privateTestProject)
	read := func(token string) *httptest.ResponseRecorder {
		return rig.send(t, token, http.MethodGet, "/api/v1/artifacts/"+hidden, nil)
	}

	for _, token := range []struct{ name, token string }{
		{"the listed person's token listing no project", listsNothing},
		{"the listed person's token listing the public project", rig.sayToken("listed-lists-the-public-project", listedPerson, brokerTestProject)},
	} {
		if answer := read(token.token); answer.Code != http.StatusNotFound {
			t.Fatalf("GET /api/v1/artifacts/%s with %s answered %d %s, want 404: the API reads the private project for the token, and the row proves nothing",
				hidden, token.name, answer.Code, cutBody(answer.Body.String()))
		}
		status, heard, _ := documentSocketAnswer(t, socket+hidden, presentingAt(t, rig.caller, hidden, token.token))
		missingStatus, missing, _ := documentSocketAnswer(t, socket+missingDocument, presentingAt(t, rig.caller, missingDocument, token.token))
		if status != http.StatusNotFound || status != missingStatus || heard != missing {
			t.Errorf("the private project's document socket answers %s %d %s, and a room no document has %d %s, want one 404, as the API answers the token",
				token.name, status, heard, missingStatus, missing)
		}
	}

	if answer := read(listsPrivate); answer.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifacts/%s with the listed person's token listing the private project answered %d %s, want 200",
			hidden, answer.Code, cutBody(answer.Body.String()))
	}
	for _, opens := range []struct {
		who, room string
		header    func() http.Header
	}{
		{"the listed person's token listing no project, on the public project's document,", rig.public.document, func() http.Header {
			return presentingAt(t, rig.caller, rig.public.document, listsNothing)
		}},
		{"the listed person's token listing the private project", hidden, func() http.Header {
			return presentingAt(t, rig.caller, hidden, listsPrivate)
		}},
		{"the listed person's sign-in", hidden, func() http.Header { return http.Header{"X-Dispatch-User": {listedPerson}} }},
	} {
		if status, heard, _ := documentSocketAnswer(t, socket+opens.room, opens.header()); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the document socket %d %s, want 101", opens.who, status, heard)
		}
	}
}

func TestADocumentSocketClosesWhenAProjectGoesPrivateOutsideItsTokensList(t *testing.T) {
	t.Parallel()
	const check = 5 * time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	rig.served.socketCheckBound = time.Hour
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	document := rig.public.document
	listsNothing := rig.sayTokenValidFor(check, "owner-lists-nothing", brokerTestPerson)
	listsPublic := rig.sayTokenValidFor(check, "owner-lists-the-public-project", brokerTestPerson, brokerTestProject)
	byToken := func(token, who string) *docstest.Peer {
		t.Helper()
		return openRigRoom(t, server, document, presentingAt(t, rig.caller, document, token), who)
	}
	type socket struct {
		what string
		peer *docstest.Peer
	}
	closing := []socket{
		{"the socket of the token listing no project", byToken(listsNothing, "the token listing no project")},
		{"the socket of the token listing the private project alone", byToken(
			rig.sayTokenValidFor(check, "owner-lists-the-private-project", brokerTestPerson, privateTestProject), "the token listing the private project")},
	}
	staying := []socket{
		{"the socket of the token listing the public project", byToken(listsPublic, "the token listing the public project")},
		{"the socket of the sign-in", openRigRoom(t, server, document, http.Header{"X-Dispatch-User": {brokerTestPerson}}, brokerTestPerson)},
	}
	next := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-1, check, 4)
	awaitArmedCountAt(t, fake, "the four sockets' check", next, 4)
	for _, open := range slices.Concat(closing, staying) {
		requireRoomOpen(t, open.what+", while the public project is public", open.peer)
	}

	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "make the public project private, its owner the rig's person", func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, brokerTestProject, brokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, brokerTestProject, model.ProjectPrivate, by)
		return err
	})
	release := lockArtifacts(t, rig.database)
	started, checked := rig.served.roomReadsStarted.Load(), rig.served.heartbeatChecks.Load()
	after := driveHeartbeats(t, fake, next, 1, check, 4)
	checksReturnAlone(t, rig.served, "the four sockets' checks at the check after the change to return, their project reads held", checked, 4)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 4 {
		t.Fatalf("the first check from roomReadInterval on started %d project reads, want one for each of the four sockets", reads)
	}
	release()
	for _, ended := range closing {
		awaitRoomDropped(t, ended.what+" at the check after the public project went private outside its list", ended.peer)
	}
	after = checkedThrough(t, rig.served, fake, after, 2, check, 2)
	awaitArmedCountAt(t, fake, "the two open sockets' check", after, 2)
	for _, open := range staying {
		requireRoomOpen(t, open.what+", once the public project went private", open.peer)
	}

	for _, token := range []struct {
		name, token string
		want        int
	}{
		{"the token listing no project", listsNothing, http.StatusNotFound},
		{"the token listing the public project", listsPublic, http.StatusOK},
	} {
		if answer := rig.send(t, token.token, http.MethodGet, "/api/v1/artifacts/"+document, nil); answer.Code != token.want {
			t.Errorf("GET /api/v1/artifacts/%s with %s, once the public project went private, answered %d %s, want %d: the check and the API read the token apart",
				document, token.name, answer.Code, cutBody(answer.Body.String()), token.want)
		}
	}
}

// socket's project read (documentSocketStillReadsRoom) holds it to that.
func TestATokenListingAPrivateProjectKeepsItsSocketUntilItsPersonLeaves(t *testing.T) {
	t.Parallel()
	const check = 5 * time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	rig.served.socketCheckBound = time.Hour
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	document := rig.private.document
	listed := rig.sayTokenValidFor(check, "listed-lists-the-private-project", listedPerson, privateTestProject)
	owner := rig.sayTokenValidFor(check, "owner-lists-the-private-project", brokerTestPerson, privateTestProject)
	read := func() *httptest.ResponseRecorder {
		return rig.send(t, listed, http.MethodGet, "/api/v1/artifacts/"+document, nil)
	}
	if answer := read(); answer.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifacts/%s with the listed person's token listing the private project answered %d %s, want 200",
			document, answer.Code, cutBody(answer.Body.String()))
	}
	byListed := openRigRoom(t, server, document, presentingAt(t, rig.caller, document, listed), "the listed person's token")
	byOwner := openRigRoom(t, server, document, presentingAt(t, rig.caller, document, owner), "the owner's token")
	next := checkedThrough(t, rig.served, fake, opened.Add(check), 1, check, 2)
	started := rig.served.roomReadsStarted.Load()

	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson, by)
		return err
	})
	next = checkedThrough(t, rig.served, fake, next, int(roomReadInterval/check)-2, check, 2)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 0 {
		t.Fatalf("the checks before %s had passed since the upgrade started %d project reads, want none: a token's socket reads its project once each roomReadInterval", roomReadInterval, reads)
	}
	awaitArmedCountAt(t, fake, "both sockets' check", next, 2)
	requireRoomOpen(t, "the listed person's token's socket, before the first project read after its person left the list", byListed)
	requireRoomOpen(t, "the owner's token's socket, while the list names the listed person", byOwner)

	release := lockArtifacts(t, rig.database)
	started = rig.served.roomReadsStarted.Load()
	checked := rig.served.heartbeatChecks.Load()
	next = driveHeartbeats(t, fake, next, 1, check, 2)
	checksReturnAlone(t, rig.served, "both sockets' checks at the first project read after the listed person left the list to return, their project reads held", checked, 2)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 2 {
		t.Fatalf("the first check from roomReadInterval on started %d project reads, want one for each of the two sockets", reads)
	}
	release()
	awaitRoomDropped(t, "the listed person's token's socket at the first project read after its person left the list", byListed)
	checkedThrough(t, rig.served, fake, next, 2, check, 1)
	requireRoomOpen(t, "the owner's token's socket, once the listed person left the list", byOwner)
	if answer := read(); answer.Code != http.StatusNotFound {
		t.Errorf("GET /api/v1/artifacts/%s with the listed person's token, once its person left the list, answered %d %s, want 404: the project read and the API read the token apart",
			document, answer.Code, cutBody(answer.Body.String()))
	}
}

// (artifactProject), under an ACCESS EXCLUSIVE lock until the release it answers runs or the test
// ends, so each read started from then on waits on it.
func lockArtifacts(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return holdLock(t, database, "lock table public.artifacts in access exclusive mode")
}

func TestABrokerTokensDocumentSocketClosesAtItsKeptEndWhileItsProjectReadIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	rig.served.socketCheckBound = time.Hour
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-revoked-while-its-project-read-is-held"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))

	read := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-1, check, 1)
	lockArtifacts(t, rig.database)
	checkOnce := func(at time.Time) time.Time {
		checked := rig.served.heartbeatChecks.Load()
		after := driveHeartbeats(t, fake, at, 1, check, 1)
		checksReturnAlone(t, rig.served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1)
		return after
	}
	started, answered := rig.served.roomReadsStarted.Load(), rig.served.roomReadsAnswered.Load()
	next := checkOnce(read)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 1 {
		t.Fatalf("the check %s after the upgrade started %d project reads, want one", read.Sub(opened), reads)
	}
	rig.broker.Says(token, ciphertoken.Introspection{Active: false})
	holds := brokerAnswerHolds()
	kept := opened.Add((read.Sub(opened)/holds + 1) * holds)
	for next.Before(kept) {
		next = checkOnce(next)
	}
	awaitArmedAt(t, fake, "the check at the end of the answer the verifier kept from the reading check", next)
	fake.Set(next)
	testwait.Receive(t, "the document socket whose token the broker revoked to close at its kept answer's end while its project read is held", peer.connection().Ended)
	if code := peer.connection().CloseFrame(); code != 0 {
		t.Fatalf("the document socket whose token the broker revoked closed with a close frame of %d, want none: the broker's refusal, not the read's bound", code)
	}
	if reads := rig.served.roomReadsAnswered.Load() - answered; reads != 0 {
		t.Fatalf("%d project reads answered before the socket closed, want none: the lock did not hold the read", reads)
	}
}

func TestADocumentSocketsProjectReadPastItsBoundClosesTheSocketForAReopen(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newDocumentSocketTokenRig(t, check, fake)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-token-whose-project-read-passes-its-bound"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))

	read := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-1, check, 1)
	lockArtifacts(t, rig.database)
	started := rig.served.roomReadsStarted.Load()
	awaitArmedAt(t, fake, "the check that reads the project again", read)
	fake.Set(read)
	testwait.Receive(t, "the document socket whose project read waits on the lock to close at the read's bound", peer.connection().Ended)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 1 {
		t.Fatalf("the check %s after the upgrade started %d project reads, want one", read.Sub(opened), reads)
	}
	if code := peer.connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the document socket whose project read passed its bound closed with a close frame of %d, want %d, on which the provider reconnects",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}

// heldCheck stands in for a document socket's broker-token check (server.brokerTokenCheck). Until
// armed it is the real check (brokerTokenStillLive); once armed it counts each call, signals it on
// entered, waits for its request's context, which only the socket's close ends while
// socketCheckBound is an hour, and signals its return on returned.
type heldCheck struct {
	served   *server
	armed    atomic.Bool
	calls    atomic.Int64
	entered  chan struct{}
	returned chan struct{}
}

func newHeldCheck(served *server) *heldCheck {
	return &heldCheck{served: served, entered: make(chan struct{}, 8), returned: make(chan struct{}, 8)}
}

func (h *heldCheck) check(r *http.Request) error {
	if !h.armed.Load() {
		return h.served.brokerTokenStillLive(r)
	}
	h.calls.Add(1)
	h.entered <- struct{}{}
	<-r.Context().Done()
	h.returned <- struct{}{}
	return r.Context().Err()
}

// newHeldCheckRig is a private-document rig whose socket checks run every second on fake, which
// the verifier reads too, whose bound on a check is an hour, so only a socket's close ends a held
// check, and whose broker-token check is held, a heldCheck set before any socket opens. It opens
// the listed person's token socket of the private project's document.
func newHeldCheckRig(t *testing.T, fake *clocktest.Fake) (*privateDocumentRig, *heldCheck, *docstest.Peer) {
	t.Helper()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: time.Second},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	rig.served.socketCheckBound = time.Hour
	held := newHeldCheck(rig.served)
	rig.served.brokerTokenCheck = held.check
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	document := rig.private.document
	listed := rig.sayToken("listed-lists-the-private-project", listedPerson, privateTestProject)
	return rig, held, openRigRoom(t, server, document, presentingAt(t, rig.caller, document, listed), "the listed person's token")
}

// A document socket's project read that refuses closes the socket while a check of its credential
// is held: the loop takes the read's answer beside the held check, and the check, whose context is
// the socket's, ends with the close. The listed person's token's socket checks each second; at the
// check before the read is due, a roomReadInterval after the upgrade, the person is taken off the
// private project's list and the artifacts table, which the read reads, is locked, and the server's
// clock moves to the read, which waits on the lock (lockWaiters). The check there asks the broker
// at its kept answer's end, by a deadline a check later (brokerTokenStillLive), so the clock moves
// on only once that check has returned: a move past its deadline before the broker's answer closes
// the socket for a reopen. The check is then held, the clock moves to the next check, which enters
// it, and one check more, where none starts while one is held. The lock goes, the read refuses the
// person, and the socket drops with no close frame; the held check then returns.
//
// Controls: a check that holds the loop until it answers (the loop waiting on startBoundedCheck's
// answer before it takes any other) leaves the read's refusal untaken, and the row gives up waiting
// for the drop; a check tick taken while a check is held starts a second check, and the row counts
// two.
func TestADocumentSocketsProjectRefusalClosesItWhileItsCheckIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig, held, byListed := newHeldCheckRig(t, fake)
	read := opened.Add(roomReadInterval)
	if next := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-1, check, 1); !next.Equal(read) {
		t.Fatalf("the check after the ones before the project read is armed for %s, want the read's time %s", next.Format(time.RFC3339Nano), read.Format(time.RFC3339Nano))
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson, by)
		return err
	})
	release := lockArtifacts(t, rig.database)
	started, checked := rig.served.roomReadsStarted.Load(), rig.served.heartbeatChecks.Load()
	awaitArmedAt(t, fake, "the project read and the check at its time", read)
	fake.Set(read)
	waitUntil(t, "the check at the project read's time to return, and the project read to wait on the lock of the artifacts", func() bool {
		return rig.served.heartbeatChecks.Load() > checked && rig.served.roomReadsStarted.Load() > started && lockWaiters(t, rig.database) > 0
	})
	held.armed.Store(true)
	awaitArmedAt(t, fake, "the check after the project read's", read.Add(check))
	fake.Set(read.Add(check))
	testwait.Receive(t, "the check after the project read's to enter the held check", held.entered)
	fake.Set(read.Add(2 * check))
	release()
	awaitRoomDropped(t, "the listed person's token's socket once its project read refused her while its check was held", byListed)
	testwait.Receive(t, "the held check to return once the socket closed", held.returned)
	if calls := held.calls.Load(); calls != 1 {
		t.Fatalf("the held check was entered %d times, want once: no check starts while one is held", calls)
	}
}

// A document socket's project read starts on time while a check of its credential is held, so a
// person who loses the project is closed within roomReadInterval and socketCheckBound whatever
// check is held. The listed person's token's socket checks each second; the check just before
// the read is due, a roomReadInterval after the upgrade, is held, and the server's clock moves to
// the read's time while it holds: the read starts (server.roomReadsStarted).
//
// Control: a read started only on a check's tick waits for the held check, and the row gives up
// waiting for the read.
func TestADocumentSocketsProjectReadStartsOnTimeWhileACheckIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig, held, byListed := newHeldCheckRig(t, fake)
	read := opened.Add(roomReadInterval)
	before := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-2, check, 1)
	held.armed.Store(true)
	fake.Set(before)
	testwait.Receive(t, "the check just before the project read to enter the held check", held.entered)
	started := rig.served.roomReadsStarted.Load()
	fake.Set(read)
	waitUntil(t, "the project read due at its time to start while the check before it is held", func() bool {
		return rig.served.roomReadsStarted.Load() > started
	})
	if calls := held.calls.Load(); calls != 1 {
		t.Fatalf("the held check was entered %d times, want once: no check starts while one is held", calls)
	}
	requireRoomOpen(t, "the listed person's token's socket, whose person still reads the project", byListed)
}
