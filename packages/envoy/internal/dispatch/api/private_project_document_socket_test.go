// private_project_document_socket_test.go holds the document socket to the rule of who reads a
// project (access.Resolve), on the private-document rig of private_project_documents_test.go: the
// socket of a private project's document opens only for a person who reads the project, a
// sign-in the check could not read opens nothing, an open socket closes once its person no longer
// reads the project, and a hidden room's refusal names the same caller in the access log as a
// missing room's. The socket of a broker-issued token, which the socket admits beside a sign-in,
// is held to the same rule on the same rig in document_socket_private_test.go.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first project read after access changes drops the two sockets that lost access without
// a close frame and leaves the owner's open. Each socket checks and reads its project at the same
// moments, a roomReadInterval apart, and the access writes come between two of them. The reads at
// the first moment after the writes are held (lockArtifacts) until every socket's check there has
// returned, since a socket whose read refuses before its check answers closes without taking that
// answer, which heartbeatChecks then never counts; the server's bound on a check and a read
// (socketCheckBound) is an hour, so a held read ends only with its answer.
func TestAnOpenDocumentSocketClosesOnceItsPersonNoLongerReadsTheProject(t *testing.T) {
	t.Parallel()
	testDocumentSocketProjectLoss(t, false, false)
}

func TestADocumentSocketRefusesUpdatesBeforeItsNextProjectRead(t *testing.T) {
	t.Parallel()
	testDocumentSocketProjectLoss(t, true, false)
}

func TestADocumentSocketKeepsItsSaveGateAcrossCallerHandoff(t *testing.T) {
	t.Parallel()
	testDocumentSocketProjectLoss(t, true, true)
}

type reissuedDocumentCaller struct{ *docs.Service }

func (socket reissuedDocumentCaller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reader := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	socket.Service.ServeHTTP(w, r.WithContext(docs.WithSocketCaller(r.Context(), docs.PersonCaller(reader.actor.ID))))
}

func TestADocumentSocketProjectReadLogsDatabaseError(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	var log bytes.Buffer
	server := &server{deps: Deps{System: rig.database, Logger: slog.New(slog.NewJSONHandler(&log, nil))}}
	request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+rig.private.document, nil)
	request.SetPathValue("room", rig.private.document)
	ctx, err := withDocumentSocketCaller(request.Context(), docs.PersonCaller(brokerTestPerson), model.BrowserActor(brokerTestPerson))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := server.documentSocketStillReadsRoom(request.WithContext(ctx)); err == nil {
		t.Fatal("the canceled database read succeeded")
	}
	if got := strings.Count(log.String(), `"level":"ERROR"`); got != 1 {
		t.Fatalf("the failed project read logged %d ERROR lines, want 1: %s", got, &log)
	}
	t.Logf("the failed project read logged one ERROR: %s", bytes.TrimSpace(log.Bytes()))
}

func testDocumentSocketProjectLoss(t *testing.T, write, reissue bool) {
	t.Helper()
	const check = roomReadInterval
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check})
	rig.served.socketCheckBound = time.Hour
	handler := rig.handler
	if reissue {
		mux := http.NewServeMux()
		documentSocketPath.Handle(mux, rig.served.documentSocketHandler(reissuedDocumentCaller{routedDocuments(t, rig.served)}))
		handler = mux
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	open := func(login, room string) *docstest.Peer {
		t.Helper()
		peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version,
			http.Header{"X-Dispatch-User": {login}}, room, crdt.New())
		if _, err := peer.AwaitAuthentication(t, version); err != nil {
			t.Fatalf("authenticate %s's socket of %s: %v", login, room, err)
		}
		testwait.Receive(t, "the room's first state answer", peer.Answers)
		return peer
	}
	listed := open(listedPerson, rig.private.document)
	public := open(unlistedPerson, rig.public.document)
	owner := open(brokerTestPerson, rig.private.document)
	var next time.Time
	if !write {
		awaitArmedCountAt(t, fake, "the three sockets' project reads and checks", opened.Add(check), 6)
		next = checkedThrough(t, rig.served, fake, opened.Add(check), 2, check, 3)
		awaitArmedCountAt(t, fake, "the three sockets' next project reads and checks", next, 6)
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson, by)
		return err
	})
	accessWrite(t, rig.database, "make the public project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, brokerTestProject, model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
	if write {
		persistence := docs.NewPgVersioned(rig.database)
		for _, target := range []struct {
			peer     *docstest.Peer
			document string
			marker   string
		}{
			{listed, rig.private.document, "Typed after removal from the project list."},
			{public, rig.public.document, "Typed after the project became private."},
		} {
			requireRoomOpen(t, "the socket before the due project read", target.peer)
			before, err := persistence.LoadDocument(t.Context(), target.document)
			if err != nil || before.Doc == nil {
				t.Fatalf("load the stored document before the write: %v (stamp %+v)", err, before.Stamp)
			}
			probe := &syncedPeer{conn: target.peer, doc: target.peer.Doc}
			probe.appendParagraph(t, target.marker)
			if err := target.peer.AskForDocument(); err != nil {
				t.Fatalf("ask the open socket for its state after the update: %v", err)
			}
			select {
			case answer := <-target.peer.Answers:
				room, err := docspeer.AnswerDoc(answer)
				if err != nil {
					t.Fatalf("decode the state answer: %v", err)
				}
				t.Errorf("room answered the post-loss update instead of retiring: includes update=%t", strings.Contains(renderDocument(t, room), target.marker))
			case <-target.peer.Ended:
				if code := target.peer.CloseFrame(); code != 4412 {
					t.Errorf("the socket closed after the refused edit with code %d, want 4412", code)
				}
				t.Logf("room retired after the post-loss update: %s", target.peer.Ending())
			case <-testwait.Context(t).Done():
				t.Fatal("the update neither reached a state answer nor ended the connection")
			}
			after, err := persistence.LoadDocument(t.Context(), target.document)
			if err != nil || after.Doc == nil {
				t.Fatalf("load the stored document after the write: %v (stamp %+v)", err, after.Stamp)
			}
			if before.Stamp.Version != after.Stamp.Version || renderDocument(t, before.Doc) != renderDocument(t, after.Doc) {
				t.Errorf("post-loss write changed stored version %d to %d: %q", before.Stamp.Version, after.Stamp.Version, renderDocument(t, after.Doc))
			} else {
				t.Logf("the refused edit did not change stored version %d", after.Stamp.Version)
			}
		}
		return
	}
	for _, peer := range []*docstest.Peer{listed, public, owner} {
		requireRoomOpen(t, "each socket, before a check read its person's changed access", peer)
	}
	release := lockArtifacts(t, rig.database)
	checked, started, answered := rig.served.heartbeatChecks.Load(), rig.served.roomReadsStarted.Load(), rig.served.roomReadsAnswered.Load()
	fake.Set(next)
	checksReturnAlone(t, rig.served, "the three sockets' checks after the access writes to return, their project reads held", checked, 3)
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 3 {
		t.Fatalf("the check after the access writes started %d project reads, want one for each of the three sockets", reads)
	}
	release()
	for _, closing := range []struct {
		what string
		peer *docstest.Peer
	}{
		{"the socket of the person taken off the private project's list", listed},
		{"the unlisted person's socket of the project made private", public},
	} {
		testwait.Receive(t, closing.what+" to close after its first project read since its person stopped reading the project", closing.peer.Ended)
		dropped, err := closing.peer.DroppedWithoutCloseFrame()
		if code := closing.peer.CloseFrame(); code != 0 || !dropped {
			t.Errorf("%s closed with a close frame of %d (its last read: %v), want none, as a sign-in that no longer resolves closes it", closing.what, code, err)
		}
	}
	waitUntil(t, "the three project reads after the access writes to answer", func() bool {
		return rig.served.roomReadsAnswered.Load() >= answered+3
	})
	checkedThrough(t, rig.served, fake, next.Add(check), 2, check, 1)
	select {
	case <-owner.Ended:
		t.Fatal("the owner's socket closed, though the owner reads the project")
	default:
	}
}

// The socket stays open through the credential checks before roomReadInterval. At that interval
// the project read sees the revoked access and drops the socket without a close frame.
func TestADocumentSocketReadsItsProjectOncePerRoomReadInterval(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	room := rig.private.document
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version,
		http.Header{"X-Dispatch-User": {listedPerson}}, room, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the listed person's socket: %v", err)
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson, by)
		return err
	})

	between := int((roomReadInterval - 1) / check)
	started := rig.served.roomReadsStarted.Load()
	reaching := opened.Add(check)
	awaitArmedCountAt(t, fake, "the socket's first check", reaching, 1)
	for range between {
		checked := rig.served.heartbeatChecks.Load()
		fake.Set(reaching)
		waitUntil(t, "the socket's check at "+reaching.Format(time.RFC3339Nano)+" to return", func() bool {
			return rig.served.heartbeatChecks.Load() > checked
		})
		if reads := rig.served.roomReadsStarted.Load() - started; reads != 0 {
			t.Fatalf("the %d checks before %s had passed since the upgrade started %d project reads, want none: a socket reads its project once each roomReadInterval", between, roomReadInterval, reads)
		}
		reaching = reaching.Add(check)
		awaitArmedCountAt(t, fake, "the socket's next check", reaching, 1)
	}
	select {
	case <-peer.Ended:
		t.Fatalf("the socket closed before %s had passed since its upgrade", roomReadInterval)
	default:
	}

	fake.Set(reaching)
	testwait.Receive(t, "the socket to close at the first project read after its person lost access", peer.Ended)
	dropped, err := peer.DroppedWithoutCloseFrame()
	if code := peer.CloseFrame(); code != 0 || !dropped {
		t.Errorf("the socket closed with a close frame of %d (its last read: %v), want none, as a sign-in that no longer resolves closes it", code, err)
	}
}

// A document socket runs one project read at a time: a read held past roomReadInterval starts no
// second read while it waits, and the read that fell due meanwhile starts once the held one has
// answered, so the socket's loop never drops the held read's answer for a read started over it.
// The listed person's socket checks every five seconds, and the server's bound on a read
// (socketCheckBound) is an hour. The artifacts table, which the read reads, is locked
// (lockArtifacts) before the read due a roomReadInterval after the upgrade, which then waits on the
// lock (lockWaiters). The row moves the server's clock on a check at a time, through the moment the
// next read is due and one check past it, each check returning: a read due at a check's moment
// starts before that check returns (whileCallerResolves), and none has. Once the lock goes, the
// held read answers and the read due meanwhile starts with the clock unmoved, and answers too; the
// socket stays open, since its person still reads the project.
//
// Control: the loop taking the read's timer while a read is in flight (whileCallerResolves without
// its roomRead == nil guard) starts a second read at the next read's moment, and the row fails at
// its count of reads started while the first was held.
func TestADocumentSocketRunsOneProjectReadAtATime(t *testing.T) {
	t.Parallel()
	const check = 5 * time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: check})
	rig.served.socketCheckBound = time.Hour
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	peer := openRigRoom(t, server, rig.private.document, http.Header{"X-Dispatch-User": {listedPerson}}, listedPerson)
	read := checkedThrough(t, rig.served, fake, opened.Add(check), int(roomReadInterval/check)-1, check, 1)

	release := lockArtifacts(t, rig.database)
	started, answered := rig.served.roomReadsStarted.Load(), rig.served.roomReadsAnswered.Load()
	checkAt := func(at time.Time) time.Time {
		t.Helper()
		checked := rig.served.heartbeatChecks.Load()
		next := driveHeartbeats(t, fake, at, 1, check, 1)
		checksReturnAlone(t, rig.served, fmt.Sprintf("the socket's check %s after the upgrade to return", at.Sub(opened)), checked, 1)
		return next
	}
	next := checkAt(read)
	waitUntil(t, "the project read due a roomReadInterval after the upgrade to wait on the lock of the artifacts", func() bool {
		return rig.served.roomReadsStarted.Load() > started && lockWaiters(t, rig.database) > 0
	})
	for !next.After(read.Add(roomReadInterval + check)) {
		next = checkAt(next)
	}
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 1 {
		t.Fatalf("with the project read started %s after the upgrade held, the socket's checks to %s after it started %d project reads, want that one alone: a second read started over the held one",
			read.Sub(opened), next.Add(-check).Sub(opened), reads)
	}
	if reads := rig.served.roomReadsAnswered.Load() - answered; reads != 0 {
		t.Fatalf("%d project reads answered while the artifacts were locked, want none: the lock did not hold the read", reads)
	}
	// The access refresh ticks on this clock too, and one that ended the epoch after the second read
	// started would start a third.
	awaitArmedCountAt(t, fake, "the socket's check and the access refresh after the last move", next, 2)

	release()
	waitUntil(t, "the held project read to answer, and the read due while it was held to start, the server's clock unmoved", func() bool {
		return rig.served.roomReadsAnswered.Load()-answered >= 1 && rig.served.roomReadsStarted.Load()-started >= 2
	})
	waitUntil(t, "the read started once the held one answered to answer", func() bool {
		return rig.served.roomReadsAnswered.Load()-answered >= 2
	})
	if reads := rig.served.roomReadsStarted.Load() - started; reads != 2 {
		t.Fatalf("once the held project read answered the socket had started %d project reads since it was held, want 2: the held one and the one due while it waited", reads)
	}
	requireRoomOpen(t, "the listed person's socket, whose person still reads the project", peer)
}

func TestADocumentSocketClosesAtProjectReadWhenItsMemberBecomesRestricted(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, credentialCheck: time.Second})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	header := http.Header{"X-Dispatch-User": {listedPerson}}
	lost := openRigRoom(t, server, rig.public.document, header, "the person off the public project's list")
	kept := openRigRoom(t, server, rig.private.document, header, "the person on the private project's list")
	testwait.Receive(t, "the public project's room to answer its first state", lost.Answers)
	testwait.Receive(t, "the private project's room to answer its first state", kept.Answers)
	accessWrite(t, rig.database, "make the listed person a restricted member", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, listedPerson, model.MemberRestricted, noWaitRestriction)
		return err
	})
	next := checkedThrough(t, rig.served, fake, opened.Add(time.Second), int(roomReadInterval/time.Second)-1, time.Second, 2)
	requireRoomOpen(t, "the restricted member's socket of the project that does not list them, before its project read", lost)
	requireRoomOpen(t, "the restricted member's socket of the project that lists them, before its project read", kept)
	fake.Set(next)
	select {
	case <-lost.Ended:
		if dropped, err := lost.DroppedWithoutCloseFrame(); !dropped {
			t.Errorf("the restricted member's socket did not disconnect without a close frame: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the restricted member's socket of the project that does not list them stayed open after its next project read")
	}
	checkedThrough(t, rig.served, fake, next.Add(time.Second), 2, time.Second, 1)
	requireRoomOpen(t, "the restricted member's socket of the project that lists them, after its project read", kept)
	if err := kept.AskForDocument(); err != nil {
		t.Fatalf("ask the room of the project that lists the restricted member for its document: %v", err)
	}
	testwait.Receive(t, "the room of the project that lists the restricted member to answer after its project read", kept.Answers)
}

func documentSocketAnswer(t *testing.T, url string, header http.Header) (status int, heard, code string) {
	t.Helper()
	connection, response, err := dialLive(t, gws.DefaultDialer, url, header)
	if connection != nil {
		_ = connection.Close()
		return response.StatusCode, "", ""
	}
	if response == nil {
		t.Fatalf("open the socket at %s: %v", url, err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	var refusal refusalAnswer
	_ = json.Unmarshal(body, &refusal)
	return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
		response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body), refusal.Code
}

// TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject: the document socket of the private
// project's document answers the unlisted person exactly as it answers a room no document has, and
// opens for the owner, for the listed person and, on the public project's document, for the
// unlisted person. A personal token is held to what the API lets it read: the owner's, which lists
// no project, opens the public project's document and is answered on the private one as on a room
// no document has.
func TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	open := func(t *testing.T, room string, header http.Header) (int, string, string) {
		t.Helper()
		return documentSocketAnswer(t, socket+room, header)
	}
	as := func(login string) http.Header { return http.Header{"X-Dispatch-User": {login}} }

	hiddenStatus, hidden, _ := open(t, rig.private.document, as(unlistedPerson))
	missingStatus, missing, _ := open(t, missingDocument, as(unlistedPerson))
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing {
		t.Errorf("the private project's document socket answers the unlisted person %d %s, and a room no document has %d %s, want one 404",
			hiddenStatus, hidden, missingStatus, missing)
	}
	for _, reader := range []struct {
		who, room, login string
	}{
		{"the private project's owner", rig.private.document, brokerTestPerson},
		{"the person its access list names", rig.private.document, listedPerson},
		{"the unlisted person, on the public project's document,", rig.public.document, unlistedPerson},
	} {
		if status, body, _ := open(t, reader.room, as(reader.login)); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the document socket %d %s, want 101", reader.who, status, body)
		}
	}
	token := http.Header{"Authorization": {"Bearer " + mintPersonalToken(t, rig.handler, brokerTestPerson, "socket", nil).Token}}
	tokenHidden, hiddenByToken, _ := open(t, rig.private.document, token)
	tokenMissing, missingByToken, _ := open(t, missingDocument, token)
	if tokenHidden != http.StatusNotFound || tokenHidden != tokenMissing || hiddenByToken != missingByToken {
		t.Errorf("the owner's personal token opens the socket of the private project's document %d %s, and of a room no document has %d %s, want one 404",
			tokenHidden, hiddenByToken, tokenMissing, missingByToken)
	}
	if status, body, _ := open(t, rig.public.document, token); status != http.StatusSwitchingProtocols {
		t.Errorf("the owner's personal token opens the socket of the public project's document %d %q, want 101", status, body)
	}
	noPerson := http.Header{"Authorization": {"Bearer " + mintPersonalToken(t, rig.handler, brokerTestPerson, "socket without person", []string{model.ScopeIssueCreate}).Token}}
	if status, body, _ := open(t, rig.public.document, noPerson); status != http.StatusUnauthorized {
		t.Errorf("a bearer without person opened the public document socket: %d %s, want 401", status, body)
	}
}

// TestTheDocumentSocketRefusesASignInItsCheckCouldNotRead: where the API's read of the sign-in fails
// - here the first read of an Identity that fails once with 503 SIGNIN_UNAVAILABLE, as a read that
// met a database restart does, while the document service's own read of the same request would
// succeed - the socket of the private project's document is refused as the API refuses a caller
// whose sign-in it could not read, with the failure's own status and code, 503 SIGNIN_UNAVAILABLE
// (refuseDocumentSocketCredential, writeAuthenticationError), and opens nothing: the socket never
// opens for a person the check could not name, neither as nobody nor as the document's owner
// (seenDocumentSocket). The same request sent again, the Identity reading it now, is the 404 of a
// room no document has.
func TestTheDocumentSocketRefusesASignInItsCheckCouldNotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	flaky := &flakyIdentity{inner: rig.served.deps.Identity}
	flaky.failures.Store(1)
	rig.served.deps.Identity = flaky
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	room := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + rig.private.document
	header := http.Header{"X-Dispatch-User": {unlistedPerson}}
	for _, want := range []struct {
		status int
		code   string
	}{
		{http.StatusServiceUnavailable, "SIGNIN_UNAVAILABLE"},
		{http.StatusNotFound, ""},
	} {
		if status, heard, code := documentSocketAnswer(t, room, header); status != want.status || (want.code != "" && code != want.code) {
			t.Errorf("the unlisted person's socket of the private project's document answers %d %s, want %d %s", status, heard, want.status, want.code)
		}
	}
}

// TestAHiddenRoomsRefusalNamesItsCallerAsAMissingRoomsDoes: the access-log line of the document
// socket's refusal of a private project's room names the unlisted person who asked, as the line of
// its refusal of a room no document has does, so the log tells neither refusal from the other by
// its caller (decideDocumentSocketCaller). The owner's socket of the same room, which opens, names the owner.
func TestAHiddenRoomsRefusalNamesItsCallerAsAMissingRoomsDoes(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, logger: logger})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	callerOf := func(room, login string) string {
		t.Helper()
		before := len(accessLines(t, logged))
		connection, response, err := dialLive(t, gws.DefaultDialer, socket+room, http.Header{"X-Dispatch-User": {login}})
		switch {
		case connection != nil:
			_ = connection.Close()
		case response == nil:
			t.Fatalf("open the socket of %s as %s: %v", room, login, err)
		default:
			_ = response.Body.Close()
		}
		return testwait.Until(t, "the access-log line of "+login+"'s socket of "+room, func() (string, bool) {
			for _, line := range accessLines(t, logged)[before:] {
				if !strings.Contains(line, " path=/ws/doc/"+room+" ") {
					continue
				}
				var fields []string
				for _, field := range strings.Fields(line) {
					if strings.HasPrefix(field, "caller_kind=") || strings.HasPrefix(field, "caller=") {
						fields = append(fields, field)
					}
				}
				return strings.Join(fields, " "), true
			}
			return "", false
		})
	}
	hidden, missing := callerOf(rig.private.document, unlistedPerson), callerOf(missingDocument, unlistedPerson)
	if want := "caller_kind=user caller=" + unlistedPerson; hidden != want || missing != want {
		t.Errorf("the refusal of the private project's room logs %q and of a room no document has %q, want both %q", hidden, missing, want)
	}
	if owner := callerOf(rig.private.document, brokerTestPerson); owner != "caller_kind=user caller="+brokerTestPerson {
		t.Errorf("the owner's socket of the private project's room logs %q, want the owner", owner)
	}
}

// TestADocumentSocketBehindIAPOpensOnlyForAPersonWhoReadsTheProject: behind IAP, where the
// assertion IAP signed names the person, the document socket of a project's document opens for
// that person while they read the project - while it is public, and once it is private and its
// access list names them - and the document service is handed each of those sockets (the rig
// counts them, servedDocuments). Once the project is private and its list does not name them, the
// room is refused as a room no document has - the same status, process header, content type and
// body - and the service is not handed it; a room no document has is the service's to refuse.
func TestADocumentSocketBehindIAPOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newIAPDocumentRig(t, time.Second, clocktest.New(time.Now()), clocktest.New(time.Now()))
	socket := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/"
	open := func(t *testing.T, room string) (int, string, int) {
		t.Helper()
		before := rig.documents.handed()
		header := rig.iap.assertion(t, rig.iap.clock.Now().Add(9*time.Minute))
		connection, response, err := dialLive(t, gws.DefaultDialer, socket+room, header)
		if connection != nil {
			_ = connection.Close()
			return response.StatusCode, "", rig.documents.handed() - before
		}
		if response == nil {
			t.Fatalf("open the socket of %s: %v", room, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
			response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body), rig.documents.handed() - before
	}
	if status, body, handed := open(t, rig.artifactID); status != http.StatusSwitchingProtocols || handed != 1 {
		t.Fatalf("the person IAP names opens the public project's document socket %d %q, the service handed %d sockets, want 101 and one", status, body, handed)
	}
	seedExec(t, rig.database, "make TEST private, owned by another person, its list naming nobody",
		`with owner as (insert into people (email, member_kind) values ('owner@example.com', 'full') returning email)
		update projects set owner = (select email from owner), visibility = 'private' where key = 'TEST'`)
	hiddenStatus, hidden, handed := open(t, rig.artifactID)
	missingStatus, missing, _ := open(t, missingDocument)
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing || handed != 0 {
		t.Errorf("the private project's document socket answers the person IAP names %d %s, handing the service %d sockets, and a room no document has %d %s, want one 404 and none handed",
			hiddenStatus, hidden, handed, missingStatus, missing)
	}
	seedExec(t, rig.database, "list the person IAP names on TEST",
		`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('TEST', 'person', 'a.person@example.com', '{"kind":"user","id":"owner@example.com"}')`)
	if status, body, handed := open(t, rig.artifactID); status != http.StatusSwitchingProtocols || handed != 1 {
		t.Errorf("the person IAP names, on the private project's list, opens its document socket %d %q, the service handed %d sockets, want 101 and one", status, body, handed)
	}
}
