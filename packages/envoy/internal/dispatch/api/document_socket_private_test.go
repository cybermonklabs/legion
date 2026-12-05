package api

// document_socket_private_test.go holds the rows of c-ds-private (INFRA-5567, after
// cybermonklabs/legion#6138 and #6343): a document socket a broker-issued token opens reads its
// room under the viewer the API resolves for the same token, with the token's credential and its
// list, at its upgrade and at every recheck, and never under the browser of the token's person.
// Each row builds a world of its own on the socket rows' fixture (newSocketWorld,
// rls_sockets_test.go), with a stub secrets broker (socketWorldOptions.broker).

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
// contracts.DocumentAdmissionRevokedCloseCode, though his browser still reads the document: a new
// browser socket to it opens, and the browser socket opened before the change is still open.
//
// The notification case hands the announced change to the document service as cmd/dispatch's
// shared listener does (docs.Service.AccessChanged; the test server runs no listener hub), on a
// world whose heartbeat comes once an hour, so the notification's recheck alone can close the
// socket. The heartbeat case hands it nothing, so the API's heartbeat
// (documentSocketStillResolves) alone can find the change.
//
// Control: the recheck reading the room under the browser of the token's person
// (model.BrowserActor of rlsMover), from AccessChanged and from the heartbeat (StillReads), leaves
// the token's socket open, and each case fails waiting for its close.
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
			w := newSocketWorld(t, socketWorldOptions{broker: true, heartbeat: c.heartbeat})
			w.listMover(t, rlsOpen)
			token := w.moverToken()
			document := w.spec[rlsOpen]
			byToken := w.openRoomWith(t, "mo's token", presentingAt(t, w.caller, document, token), document)
			byBrowser := w.openRoom(t, rlsMover, document)

			makeRLSPrivate(t, w.database, w.deps.Events, rlsOpen)
			if c.notify {
				documents, ok := w.deps.Docs.(*docs.Service)
				if !ok {
					t.Fatalf("the world's document service is %T, want *docs.Service", w.deps.Docs)
				}
				documents.AccessChanged()
			}
			if code := closedWith(t, "the close of mo's token's socket once OPEN went private", byToken); code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Fatalf("mo's token's socket of OPEN's document closed with %d once OPEN went private, want %d", code, contracts.DocumentAdmissionRevokedCloseCode)
			}
			requireOpenRoom(t, "a new socket of mo's browser in OPEN's document after it went private", w.openRoom(t, rlsMover, document))
			requireOpenRoom(t, "mo's browser socket opened in OPEN's document before it went private", byBrowser)
		})
	}
}
