package api

// document_socket_private_test.go holds the rows of c-ds-private: a document socket a
// broker-issued token opens reads its room under the viewer the API resolves for the same token,
// with the token's credential and its list, at its upgrade and at every recheck, and never under
// the browser of the token's person. Each row builds a world of its own on the socket rows' fixture
// (newSocketWorld, rls_sockets_test.go), with a stub secrets broker (socketWorldOptions.broker).

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// moverToken says to w's stub broker a broker-issued token of rlsMover's own (the project scope
// person, personScopedTokenAnswer), bound to w's caller's key and listing no project, and answers
// it: the token sees each public project rlsMover sees and no private one, whichever access list
// names him.
func (w *socketWorld) moverToken() string {
	const token = "a-token-of-mos-listing-no-project"
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Person = rlsMover
	w.broker.Says(token, answer)
	return token
}

// documents is w's document service, to which a row hands an announced access change as
// cmd/dispatch's shared listener does (docs.Service.AccessChanged): the test server runs no
// listener hub.
func (w *socketWorld) documents(t *testing.T) *docs.Service {
	t.Helper()
	documents, ok := w.deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the world's document service is %T, want *docs.Service", w.deps.Docs)
	}
	return documents
}

// roomReads is a request store's tracer (socketWorldOptions.requestTracer) that counts the reads
// of one document's room by the caller each ran for: each statement started under a viewer
// access.ResolveCaller resolved for a caller (model.Viewer.Credential) whose arguments name the
// room. A document socket's admission (readAdmittedIssue) reads its room so under the socket's own
// caller, and so does each of its rechecks, an access notification's and a heartbeat's
// (docs.Service.StillReads), once. It counts nothing until watch names the room.
type roomReads struct {
	mu   sync.Mutex
	room string
	by   map[roomReader]int
}

// roomReader is the caller a viewer was resolved for, by its kind and id.
type roomReader struct{ kind, id string }

// watch counts the reads of room from now on.
func (r *roomReads) watch(room string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.room, r.by = room, map[roomReader]int{}
}

// under is how many reads of the watched room have started under a viewer resolved for caller.
func (r *roomReads) under(caller model.Actor) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.by[roomReader{kind: caller.Kind, id: caller.ID}]
}

// started counts a statement started under ctx with args when it reads the watched room under a
// caller's viewer.
func (r *roomReads) started(ctx context.Context, args []any) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.Credential == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.room != "" && slices.Contains(args, any(r.room)) {
		r.by[roomReader{kind: viewer.Credential.Kind, id: viewer.Credential.ID}]++
	}
}

func (r *roomReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.started(ctx, data.Args)
	return ctx
}

func (r *roomReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart counts the caller's statements of a request pool's pipeline
// (store.RequestPipeline), in which the pool sends a statement under a viewer, and each statement
// of any other batch.
func (r *roomReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, _ := store.RequestPipeline(data.Batch)
	for _, statement := range queued {
		r.started(ctx, statement.Arguments)
	}
	return ctx
}

func (r *roomReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *roomReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// roomEnded reports whether peer's socket has ended.
func roomEnded(peer *docstest.Peer) bool {
	select {
	case <-peer.Ended:
		return true
	default:
		return false
	}
}

// awaitReadsOrEnd waits until reads has counted want reads of its room under caller's viewer, or
// until peer's socket ends, whichever comes first: a row that then requires the socket open fails
// there once it ended, rather than waiting for reads its end stopped.
func awaitReadsOrEnd(t *testing.T, what string, reads *roomReads, caller model.Actor, want int, peer *docstest.Peer) {
	t.Helper()
	testwait.Until(t, what+", or the end of its socket", func() (int, bool) {
		read := reads.under(caller)
		return read, read >= want || roomEnded(peer)
	})
}

// TestADocumentSocketReadsWhatItsTokenSeesNotItsPersonsBrowser (c-ds-private): rlsMover, a full
// member, is on the access list of the private project rlsHush, and his broker-issued token lists
// no project. GET /api/v1/artifacts/{id} with the token answers rlsHush's spec 404, the control
// that the token does not see rlsHush. The token's socket to that spec's room is refused 404 too,
// the answer the same token's socket to a room nobody holds gets, and its socket to the room of the
// public rlsOpen's spec opens. His own browser's socket to rlsHush's spec opens, so the refusal is
// the token's list and not his access.
//
// Control: the admission reading a token socket's room under the browser of the token's person
// (model.BrowserActor of rlsMover) admits the token's socket to rlsHush's spec, and the row fails
// there.
func TestADocumentSocketReadsWhatItsTokenSeesNotItsPersonsBrowser(t *testing.T) {
	t.Parallel()
	w := newSocketWorld(t, socketWorldOptions{broker: true})
	w.listMover(t, rlsHush)
	token := w.moverToken()
	hidden, open, nobodys := w.spec[rlsHush], w.spec[rlsOpen], uuid.NewString()

	if read := w.serve(t, w.caller.presenting(t, http.MethodGet, "/api/v1/artifacts/"+hidden, token, nil)); read.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/artifacts/%s with mo's token answered %d %s, want 404: the token lists no project, and the row proves nothing", hidden, read.Code, cutBody(read.Body.String()))
	}
	status, body := w.roomRefusalWith(t, "mo's token", presentingAt(t, w.caller, hidden, token), hidden)
	wantStatus, wantBody := w.roomRefusalWith(t, "mo's token", presentingAt(t, w.caller, nobodys, token), nobodys)
	if status != http.StatusNotFound || status != wantStatus || body != wantBody {
		t.Fatalf("mo's token's upgrade to HUSH's document answered %d %q, and to a room nobody holds %d %q, want 404 for both, the answer the API gives the same token", status, body, wantStatus, wantBody)
	}
	requireOpenRoom(t, "mo's token in OPEN's document", w.openRoomWith(t, "mo's token", presentingAt(t, w.caller, open, token), open))
	requireOpenRoom(t, "mo's browser in HUSH's document", w.openRoom(t, rlsMover, hidden))
}

// TestADocumentSocketClosesWhenAProjectGoesPrivateOutsideItsTokensList (c-ds-private): rlsMover is
// on the access list of the public project rlsOpen, and his broker-issued token lists no project.
// His token's socket and his browser's socket are open on rlsOpen's spec when the owner makes
// rlsOpen private through the access package's write, which announces
// store.AccessChangedChannel, and rlsMover stays on its list. The token's socket closes with
// contracts.DocumentAdmissionRevokedCloseCode, though his browser still reads the document: the
// browser socket opened before the change is still open once its own recheck after the change has
// run, and a new browser socket to it opens.
//
// The notification case hands the announced change to the document service as cmd/dispatch's
// shared listener does (docs.Service.AccessChanged; the test server runs no listener hub), on a
// world whose heartbeat comes once an hour, so the notification's recheck alone can close the
// socket. The heartbeat case hands it nothing, so the API's heartbeat
// (documentSocketStillResolves) alone can find the change.
//
// The browser socket is required open only once its own recheck has run, whichever order the two
// sockets' rechecks run in. Each recheck reads the room under its own socket's caller (roomReads),
// and the row counts the reads under his browser's viewer since the change: the token's socket
// adds none, and the new browser socket none either, since it is dialed after. One socket's
// rechecks run one at a time, so a recheck's read begins only once the recheck before it returned
// with the socket open. The heartbeat case waits for the third such read: the first may have
// resolved his viewer before the change, the second resolved it and read the room after, and the
// third began once the second returned. The notification case hands the change again once the
// first recheck has begun reading, and waits for the second recheck's read.
//
// Controls: the recheck reading the room under the browser of the token's person
// (model.BrowserActor of rlsMover), from AccessChanged and from the heartbeat (StillReads), leaves
// the token's socket open, and each case fails waiting for its close. The recheck of a sign-in's
// socket reading its room under the browser of a login no list names (model.BrowserActor of
// rlsMember, from StillReads) closes the browser socket once rlsOpen is private, and each case
// fails requiring it open.
func TestADocumentSocketClosesWhenAProjectGoesPrivateOutsideItsTokensList(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		heartbeat time.Duration
		notify    bool
	}{
		{name: "the access notification closes it", heartbeat: time.Hour, notify: true},
		{name: "the heartbeat closes it", heartbeat: socketHeartbeat},
	} {
		t.Run(c.name, func(t *testing.T) {
			reads := &roomReads{}
			w := newSocketWorld(t, socketWorldOptions{broker: true, heartbeat: c.heartbeat, requestTracer: reads})
			w.listMover(t, rlsOpen)
			token := w.moverToken()
			document := w.spec[rlsOpen]
			reads.watch(document)
			byToken := w.openRoomWith(t, "mo's token", presentingAt(t, w.caller, document, token), document)
			byBrowser := w.openRoom(t, rlsMover, document)
			documents := w.documents(t)

			makeRLSPrivate(t, w.database, w.deps.Events, rlsOpen)
			browser := model.BrowserActor(rlsMover)
			changed := reads.under(browser)
			if c.notify {
				documents.AccessChanged()
			}
			if code := closedWith(t, "the close of mo's token's socket once OPEN went private", byToken); code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("mo's token's socket of OPEN's document closed with %d once OPEN went private, want %d", code, contracts.DocumentAdmissionRevokedCloseCode)
			}
			if c.notify {
				awaitReadsOrEnd(t, "the read of OPEN's document by the access recheck of mo's browser socket since OPEN went private", reads, browser, changed+1, byBrowser)
				documents.AccessChanged()
				awaitReadsOrEnd(t, "the read by the second access recheck of mo's browser socket, asked once the first had begun reading", reads, browser, changed+2, byBrowser)
			} else {
				awaitReadsOrEnd(t, "the third read of OPEN's document by a heartbeat of mo's browser socket since OPEN went private", reads, browser, changed+3, byBrowser)
			}
			requireOpenRoom(t, "mo's browser socket opened in OPEN's document before it went private, once its own recheck since has returned", byBrowser)
			requireOpenRoom(t, "a new socket of mo's browser in OPEN's document after it went private", w.openRoom(t, rlsMover, document))
		})
	}
}

// TestATokenListingAPrivateProjectKeepsItsSocketUntilItsPersonLeaves (c-ds-private): rlsMover is
// on the access list of the private project rlsHush, and his broker-issued token lists rlsHush.
// GET /api/v1/artifacts/{id} with the token answers 200 for rlsHush's spec, and the token's socket
// to that spec's room opens. After an access recheck and three heartbeats it is still open. Then
// the owner takes rlsMover off rlsHush's list through the access package's write, and after the
// next access recheck the socket closes with contracts.DocumentAdmissionRevokedCloseCode. Each
// access recheck is handed to the document service as cmd/dispatch's shared listener hands an
// announced change (docs.Service.AccessChanged).
//
// The row waits on the recheck and the heartbeats as events and sleeps through neither. Each
// heartbeat of a token's socket asks the broker-token check first (server.brokerTokenHeartbeat),
// and the row holds every heartbeat there until it has waited on the recheck, so meanwhile the
// socket's only reads of its room under the token's viewer (roomReads) are its rechecks'. The row
// asks one, asks a second once the first has begun reading, and waits for the second's read,
// which begins only once the first returned with the socket open. Then it lets the heartbeats
// through and waits for the fourth, which begins only once the third returned with the socket
// open.
//
// Controls: the recheck reading a token caller's room under the browser of the token's session
// (model.BrowserActor of the session the token names, from StillReads) closes the socket at its
// first recheck, and the row fails requiring it open after the access recheck. The admission
// reading the room so (readAdmittedIssue) refuses the upgrade 404, and the row fails opening the
// socket.
func TestATokenListingAPrivateProjectKeepsItsSocketUntilItsPersonLeaves(t *testing.T) {
	t.Parallel()
	reads := &roomReads{}
	w := newSocketWorld(t, socketWorldOptions{broker: true, requestTracer: reads})
	w.listMover(t, rlsHush)
	const token = "a-token-of-mos-listing-hush"
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Person = rlsMover
	answer.Projects = []string{rlsHush}
	w.broker.Says(token, answer)
	// The token's caller is the session the broker names for it (brokerTokenActor).
	caller := model.Actor{Kind: "session", ID: answer.Session}
	hidden := w.spec[rlsHush]
	if read := w.serve(t, w.caller.presenting(t, http.MethodGet, "/api/v1/artifacts/"+hidden, token, nil)); read.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/artifacts/%s with mo's token listing HUSH answered %d %s, want 200", hidden, read.Code, cutBody(read.Body.String()))
	}

	// beats counts the heartbeats of the token's socket, and each waits at its broker-token check
	// until held closes. No socket is open yet, so no heartbeat reads the server's check while the
	// row replaces it.
	var beats atomic.Int64
	held := make(chan struct{})
	letThrough := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, letThrough)
	check := w.served.brokerTokenHeartbeat
	w.served.brokerTokenHeartbeat = func(r *http.Request) error {
		beats.Add(1)
		select {
		case <-held:
			return check(r)
		case <-r.Context().Done():
			return r.Context().Err()
		}
	}

	reads.watch(hidden)
	byToken := w.openRoomWith(t, "mo's HUSH token", presentingAt(t, w.caller, hidden, token), hidden)
	opened := reads.under(caller)
	documents := w.documents(t)
	documents.AccessChanged()
	awaitReadsOrEnd(t, "the read of HUSH's document by the access recheck of mo's HUSH token socket", reads, caller, opened+1, byToken)
	documents.AccessChanged()
	awaitReadsOrEnd(t, "the read by the second access recheck of mo's HUSH token socket, asked once the first had begun reading", reads, caller, opened+2, byToken)
	requireOpenRoom(t, "mo's HUSH token in HUSH's document after an access recheck", byToken)

	letThrough()
	testwait.Until(t, "the fourth heartbeat of mo's HUSH token socket, or the end of its socket", func() (int64, bool) {
		beat := beats.Load()
		return beat, beat >= 4 || roomEnded(byToken)
	})
	requireOpenRoom(t, "mo's HUSH token in HUSH's document after an access recheck and three heartbeats", byToken)

	w.unlistMover(t, rlsHush)
	documents.AccessChanged()
	if code := closedWith(t, "the close of mo's HUSH token socket once mo left HUSH", byToken); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("mo's HUSH token socket closed with %d once mo left HUSH, want %d", code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}
