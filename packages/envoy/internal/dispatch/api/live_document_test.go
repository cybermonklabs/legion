package api

import (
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

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The document view's rows: a page subscribes
// {"kind":"document","artifact_id":...} on GET /ws/live and is sent
// one document_start, then a document frame at each change of the text read's token or of the
// editor count, and nothing for a read that changed neither. Every "no frame" row is bracketed: a
// row whose subscription stays reads the frame of a later change it makes as the very next frame
// of that subscription, and a row whose subscription was refused, ended or unsubscribed keeps a
// second subscription, a document view of another document, and reads that view's frame of a
// change with no frame of the silent sub before it.

// documentViewEpoch is where the fake that a row's watches wait their rereads on stands
// (server.documentViewClock) until the row moves it.
var documentViewEpoch = time.Date(2026, time.December, 5, 0, 0, 0, 0, time.UTC)

// documentEditorsNotice is the channel the document service passes to a document's watches
// (docs' documentEditorsChannel): a notice on it that names a document whose editors did not move
// wakes that document's watch with nothing changed.
const documentEditorsNotice = "dispatch_document_editors"

// documentViewRig is a registered server whose live socket a row subscribes document views on,
// over a document service of its own with its test hooks on (docs.Deps.TestHooks), whose room sync
// runs on a listener hub of its own as cmd/dispatch runs it, so the view's watch hears the notice
// of every write. The socket's pings and its pong deadline run on fakes nobody moves
// (Deps.LiveSocketPingClock, Deps.LiveSocketClock): a row that holds the socket's writer is never
// pinged and never closed for a late pong, however long its held steps take, and no heartbeat takes
// a turn of the writer.
type documentViewRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	served    *server
	url       string
	// reads is the server's beforeDocumentViewRead: each read a watch makes, counted, and held or
	// failed where the row asks.
	reads *documentViewReads
	// listener gates the dials of the document service's listener hub, and listening takes a
	// token at each LISTEN that hub stands (runDocumentRoomSyncDialing).
	listener  *listenerGate
	listening <-chan struct{}
}

// newDocumentViewRig starts the rig. rereads, when given, is the clock the watches wait their
// rereads on (server.documentViewClock); nil leaves the real clock.
func newDocumentViewRig(t *testing.T, rereads *clocktest.Fake) *documentViewRig {
	t.Helper()
	var documents *docs.Service
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{
			Store: database, Identity: headerIdentity(database), Origins: testOrigins,
			Settle: pastTheRun, MarkWait: 50 * time.Millisecond, TestHooks: true,
		})
		shutDownAtEnd(t, documents)
		return documents
	})
	listener := &listenerGate{}
	listening := runDocumentRoomSyncDialing(t, documents, listener.dial(documentListenerDial(database, documents)))
	testwait.Receive(t, "the document service's listener hub to listen", listening)
	reads := newDocumentViewReads(t)
	served.beforeDocumentViewRead = reads.before
	if rereads != nil {
		served.documentViewClock = rereads
	}
	served.deps.LiveSocketClock, served.deps.LiveSocketPingClock = clocktest.Held(), clocktest.Held()
	httpServer := httptest.NewServer(handler)
	testcleanup.Add(t, httpServer.Close)
	return &documentViewRig{
		handler: handler, database: database, documents: documents, served: served,
		url:   "ws" + strings.TrimPrefix(httpServer.URL, "http") + liveSocketPattern + "?" + contracts.LiveSocketWebBuildParam + "=dev",
		reads: reads, listener: listener, listening: listening,
	}
}

// dial opens alice's live socket and reads it.
func (rig *documentViewRig) dial(t *testing.T) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, rig.url, asUser("alice")).servedBy(rig.database).read()
}

// socket is the one live socket open on the server.
func (rig *documentViewRig) socket(t *testing.T) *liveSocket {
	t.Helper()
	return testwait.Until(t, "the one live socket open on the server", func() (*liveSocket, bool) {
		open := rig.served.liveSockets.all()
		if len(open) != 1 {
			return nil, false
		}
		return open[0], true
	})
}

// edit appends markdown to the document through the API, as `dispatch doc-edit` does: no room
// and no browser.
func (rig *documentViewRig) edit(t *testing.T, artifactID, markdown string) {
	t.Helper()
	if response := editDocument(t, rig.handler, artifactID, insertAtEnd(markdown)); response.Code != http.StatusOK {
		t.Fatalf("edit %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
}

// wakeWatch wakes the watch of artifactID with nothing changed: a notice on the editors channel
// naming the document.
func (rig *documentViewRig) wakeWatch(t *testing.T, artifactID string) {
	t.Helper()
	notifyChannel(t, rig.database, documentEditorsNotice, artifactID)
}

// awaitWatchRead waits until the watch of artifactID has finished a read that started after the
// call: it wakes the watch and waits for a read to start, then wakes it again and waits for the
// next read to start, which the watch starts only once the read before it is done (it makes one
// read at a time, server.beforeDocumentViewRead). That first read began after every write the row
// made before the call had committed, so what it wrote to the subscriptions' slots holds them.
func (rig *documentViewRig) awaitWatchRead(t *testing.T, artifactID, what string) {
	t.Helper()
	started := rig.reads.count(artifactID)
	rig.wakeWatch(t, artifactID)
	rig.reads.awaitStarted(t, artifactID, started+1, what+": a read begun after the call")
	rig.wakeWatch(t, artifactID)
	rig.reads.awaitStarted(t, artifactID, started+2, what+": the read after it, begun once it was done")
}

// dropNotices makes the document service drop every notice of artifactID it hears
// (docs.Service.DropDocumentNotices) and answers how many it had dropped before.
func (rig *documentViewRig) dropNotices(t *testing.T, artifactID string) int {
	t.Helper()
	if err := rig.documents.DropDocumentNotices(artifactID, true); err != nil {
		t.Fatalf("drop the notices of %s: %v", artifactID, err)
	}
	dropped, err := rig.documents.DroppedDocumentNotices(artifactID)
	if err != nil {
		t.Fatalf("count the dropped notices of %s: %v", artifactID, err)
	}
	return dropped
}

// passNotices lets the next notices of artifactID through again.
func (rig *documentViewRig) passNotices(t *testing.T, artifactID string) {
	t.Helper()
	if err := rig.documents.DropDocumentNotices(artifactID, false); err != nil {
		t.Fatalf("let the notices of %s through: %v", artifactID, err)
	}
}

// awaitDroppedNotice waits until the document service has dropped a notice of artifactID past the
// since it had dropped before (dropNotices).
func (rig *documentViewRig) awaitDroppedNotice(t *testing.T, artifactID string, since int, what string) {
	t.Helper()
	testwait.Until(t, what+" dropped at the process", func() (int, bool) {
		dropped, err := rig.documents.DroppedDocumentNotices(artifactID)
		if err != nil {
			t.Fatalf("count the dropped notices of %s: %v", artifactID, err)
		}
		return dropped, dropped > since
	})
}

// awaitEditorCount waits until the document service counts want editors of artifactID.
func (rig *documentViewRig) awaitEditorCount(t *testing.T, artifactID string, want int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: the editor count of %s to read %d", what, artifactID, want), func() (string, bool) {
		count, err := rig.documents.EditorCount(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("count the editors of %s: %v", artifactID, err)
		}
		return countText(count), count != nil && *count == want
	})
}

// endDocumentListener ends the backend of the document service's listener connection, as a lost
// connection ends it, and returns once that backend has left pg_stat_activity: pg_terminate_backend
// answers once it has signalled the backend, and a notice committed before the backend exits still
// reaches the hub through it. The backends to end are read in a materialized CTE whose filter
// names the listener, so the terminate runs for that backend alone: in the WHERE beside the
// filter, Postgres may run the cheaper call first and end every backend of the server, other
// tests' among them.
func (rig *documentViewRig) endDocumentListener(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var ended []int32
	if err := rig.database.Pool.QueryRow(ctx, `
		with listener as materialized (
			select pid from pg_stat_activity
			where datname = current_database() and application_name = $1
		)
		select coalesce(array_agg(pid), '{}') from listener where pg_terminate_backend(pid)
	`, docs.ListenerApplicationPrefix+rig.documents.ProcessID()).Scan(&ended); err != nil || len(ended) == 0 {
		t.Fatalf("end the document service's listener connection: ended %v (%v), want its backend", ended, err)
	}
	waitUntil(t, "the document service's ended listener backend to leave pg_stat_activity", func() bool {
		var left int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*)::int from pg_stat_activity where pid = any($1)`, ended).Scan(&left); err != nil {
			t.Fatalf("read the ended listener backend: %v", err)
		}
		return left == 0
	})
}

// listenerGate holds the dials of the document service's listener hub while the row has closed it,
// so a notice committed while the hub has no connection reaches nobody, as one sent across a lost
// connection does.
type listenerGate struct {
	mu   sync.Mutex
	shut chan struct{}
	// waiting counts the dials waiting at the closed gate.
	waiting atomic.Int32
}

func (gate *listenerGate) dial(next func(context.Context) (*pgx.Conn, error)) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (*pgx.Conn, error) {
		gate.mu.Lock()
		shut := gate.shut
		gate.mu.Unlock()
		if shut != nil {
			gate.waiting.Add(1)
			defer gate.waiting.Add(-1)
			select {
			case <-shut:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return next(ctx)
	}
}

func (gate *listenerGate) close() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.shut == nil {
		gate.shut = make(chan struct{})
	}
}

func (gate *listenerGate) open() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.shut != nil {
		close(gate.shut)
		gate.shut = nil
	}
}

// awaitHeldDial waits until the hub's redial waits at the closed gate.
func (gate *listenerGate) awaitHeldDial(t *testing.T) {
	t.Helper()
	waitUntil(t, "the listener hub's redial held at the closed gate", func() bool { return gate.waiting.Load() > 0 })
}

// documentViewReads is a server's beforeDocumentViewRead for a row that counts the reads a document
// view's watch makes, holds them, or fails them: it counts each read of a document as it starts,
// then, while the row holds that document's reads, waits until the row lets them go, and answers
// the error the row set for that document, nil for none.
type documentViewReads struct {
	mu      sync.Mutex
	started map[string]int
	waiting map[string]int
	gates   map[string]chan struct{}
	failing map[string]error
	// done lets every held read go at the test's end, ahead of the cleanups that wait for the
	// socket's subscriptions.
	done chan struct{}
}

func newDocumentViewReads(t *testing.T) *documentViewReads {
	reads := &documentViewReads{
		started: map[string]int{}, waiting: map[string]int{}, gates: map[string]chan struct{}{},
		failing: map[string]error{}, done: make(chan struct{}),
	}
	testcleanup.Add(t, func() { close(reads.done) })
	return reads
}

func (reads *documentViewReads) before(ctx context.Context, artifactID string) error {
	reads.mu.Lock()
	reads.started[artifactID]++
	gate := reads.gates[artifactID]
	if gate != nil {
		reads.waiting[artifactID]++
	}
	reads.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
		case <-reads.done:
		}
		reads.mu.Lock()
		reads.waiting[artifactID]--
		reads.mu.Unlock()
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	return reads.failing[artifactID]
}

// count is how many reads of artifactID's watch have started.
func (reads *documentViewReads) count(artifactID string) int {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	return reads.started[artifactID]
}

// awaitStarted waits until n reads of artifactID's watch have started.
func (reads *documentViewReads) awaitStarted(t *testing.T, artifactID string, n int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s (%d reads of the watch of %s started)", what, n, artifactID), func() (int, bool) {
		started := reads.count(artifactID)
		return started, started >= n
	})
}

// hold makes every read of artifactID's watch that starts from now on wait until release.
func (reads *documentViewReads) hold(artifactID string) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if reads.gates[artifactID] == nil {
		reads.gates[artifactID] = make(chan struct{})
	}
}

// awaitHeld waits until a read of artifactID's watch waits at the hold.
func (reads *documentViewReads) awaitHeld(t *testing.T, artifactID, what string) {
	t.Helper()
	testwait.Until(t, what+" held", func() (int, bool) {
		reads.mu.Lock()
		defer reads.mu.Unlock()
		return reads.waiting[artifactID], reads.waiting[artifactID] > 0
	})
}

// release lets every held read of artifactID's watch go, and holds none after.
func (reads *documentViewReads) release(artifactID string) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if gate := reads.gates[artifactID]; gate != nil {
		close(gate)
		delete(reads.gates, artifactID)
	}
}

// fail makes every read of artifactID's watch fail with err from now on; nil ends that.
func (reads *documentViewReads) fail(artifactID string, err error) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if err == nil {
		delete(reads.failing, artifactID)
		return
	}
	reads.failing[artifactID] = err
}

// documentView is a page's document view of artifactID.
func documentView(artifactID string) LiveView {
	id, _ := json.Marshal(artifactID)
	return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: liveDocumentView}, ArtifactID: id}
}

// subscribeDocument subscribes sub to artifactID's document view and answers its start.
func subscribeDocument(t *testing.T, client *socketClient, sub, artifactID string) LiveDocumentStart {
	t.Helper()
	client.send(t, liveSubscribe(sub, documentView(artifactID), ""))
	return awaitDocumentStart(t, client, sub)
}

// awaitDocumentStart is the client's next frame, which must be sub's document_start.
func awaitDocumentStart(t *testing.T, client *socketClient, sub string) LiveDocumentStart {
	t.Helper()
	frame := client.next(t, "the document_start of "+sub)
	start, ok := frame.(LiveDocumentStart)
	if !ok || start.Sub != sub {
		t.Fatalf("frame = %+v, want the document_start of %s", frame, sub)
	}
	return start
}

// awaitDocumentFrame is the client's next frame, which must be one of sub's document frames: any
// other frame before it, of sub or of another subscription the row holds or held, fails the row.
func awaitDocumentFrame(t *testing.T, client *socketClient, sub string) LiveDocumentFrame {
	t.Helper()
	frame := client.next(t, "a document frame of "+sub)
	change, ok := frame.(LiveDocumentFrame)
	if !ok || change.Sub != sub {
		t.Fatalf("frame = %+v, want a document frame of %s and nothing before it", frame, sub)
	}
	return change
}

// awaitDocumentRefusal is the client's next frame, which must be an error frame refusing sub.
func awaitDocumentRefusal(t *testing.T, client *socketClient, sub string) LiveError {
	t.Helper()
	frame := client.next(t, "the error frame of "+sub)
	refusal, ok := frame.(LiveError)
	if !ok || refusal.Sub != sub {
		t.Fatalf("frame = %+v, want an error frame refusing %s", frame, sub)
	}
	return refusal
}

// requireNoFrameUnread fails when the socket was sent any frame but a heartbeat that the row has
// not read, or has ended. It waits for nothing: it reads only what the socket's reader has queued
// at the call. A frame sent late is caught by the row's bracket, the next frame it reads.
func requireNoFrameUnread(t *testing.T, client *socketClient, what string) {
	t.Helper()
	for {
		select {
		case data := <-client.frames:
			if _, beat := decodeSocketFrame(t, data).(LiveHeartbeat); !beat {
				t.Fatalf("%s: the socket sent %.300s", what, data)
			}
		default:
			if !client.open() {
				t.Fatalf("%s: the socket ended (%v)", what, client.err)
			}
			return
		}
	}
}

// documentViewText is what a row reads of GET /api/v1/artifacts/{id}/text: the values a document
// view's frames carry beside the editors, and the markdown.
type documentViewText struct {
	Markdown  string `json:"markdown"`
	Token     string `json:"token"`
	Unsettled bool   `json:"unsettled"`
	Version   *int   `json:"version"`
}

func readDocumentText(t *testing.T, handler http.Handler, artifactID string) documentViewText {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the text read of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return decodeBody[documentViewText](t, response)
}

// textReadRefusal is the code the text read of artifactID refuses alice with.
func textReadRefusal(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if response.Code == http.StatusOK {
		t.Fatalf("the text read of %q answered 200 %s, want a refusal", artifactID, response.Body.String())
	}
	return decodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code
}

// requireDocumentState fails unless a frame's token, unsettled and version are the text read's.
func requireDocumentState(t *testing.T, what, token string, unsettled bool, version *int, read documentViewText) {
	t.Helper()
	if token != read.Token || unsettled != read.Unsettled || countText(version) != countText(read.Version) {
		t.Fatalf("%s carries token %s, unsettled %t, version %s; the text read answers token %s, unsettled %t, version %s",
			what, token, unsettled, countText(version), read.Token, read.Unsettled, countText(read.Version))
	}
}

// requireEditors fails unless a frame's editor count is want.
func requireEditors(t *testing.T, what string, editors *int, want int) {
	t.Helper()
	if editors == nil || *editors != want {
		t.Fatalf("%s counts %s editors, want %d", what, countText(editors), want)
	}
}

// countText is a count as JSON writes it: null for nil.
func countText(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

// holdWriterIdle holds client's socket's writer at a look that finds nothing waiting
// (idleWriterHold), after the writer has written every frame the socket was sent before the call:
// it arms the hold and sends a subscribe the socket refuses itself, whose refusal is the frame that
// takes the writer round to that look, and reads that refusal, which went out before the hold.
//
// The client reads a frame as soon as the writer has written it, so the writer's look after the
// frame before the nudge can come after the arm, and the hold is then taken at that look, with the
// refusal still to come. Held there, the writer leaves the refusal on the hub's queue, where the
// helper finds it: it arms the hold again and lets the writer go, and the writer writes the
// refusal and is held at the look after it.
func holdWriterIdle(t *testing.T, client *socketClient, socket *liveSocket, writer *idleWriterHold) {
	t.Helper()
	writer.holdNext()
	client.send(t, liveSubscribe("nudge", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: "no-such-view"}}, ""))
	arrived := client.arrival()
	writer.waitHeld(t)
	var arrival socketArrival
	written := false
	waitUntil(t, "the nudge's refusal at the client, or on the hub's queue behind the held writer", func() bool {
		select {
		case arrival = <-arrived:
			written = true
			return true
		default:
			return len(socket.queue) > 0
		}
	})
	if !written {
		writer.holdNext()
		writer.release()
		writer.waitHeld(t)
		arrival = testwait.Receive(t, "the error frame of nudge", arrived)
	}
	if arrival.ended {
		t.Fatalf("the socket ended (%v) waiting for the error frame of nudge", arrival.err)
	}
	frame := decodeSocketFrame(t, arrival.data)
	refusal, ok := frame.(LiveError)
	if !ok || refusal.Sub != "nudge" {
		t.Fatalf("frame = %+v, want an error frame refusing nudge", frame)
	}
	if refusal.Code != "INVALID_FRAME" {
		t.Fatalf("the nudge's refusal = %+v, want INVALID_FRAME", refusal)
	}
}

// holdWriterIdle holds the writer after the nudge's refusal also where the writer's look after
// the frame before the nudge comes only once the hold is armed. A wrap of the writer's beforePick
// makes that look, the first one after document_start, wait until holdWriterIdle arms the hold,
// so the hold is first taken there, before the refusal is written. A helper that keeps that hold
// waits for the refusal until the test binary's deadline.
func TestHoldWriterIdleHoldsTheWriterAfterTheNudgesRefusal(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	writer := newIdleWriterHold(t)
	armed := make(chan struct{})
	var watching atomic.Bool
	rig.served.liveWriterBeforePick = func(socket *liveSocket, takesStream bool) {
		if takesStream && len(socket.stream) == 0 && watching.CompareAndSwap(true, false) {
			select {
			case <-armed:
			case <-writer.done:
				return
			}
		}
		writer.beforePick(socket, takesStream)
	}
	issue := createInteractionIssue(t, rig.handler, "TEST", "A held writer", "The watched text.")
	// The writer is held at its first look, before the socket is sent anything, so the next look
	// that finds nothing waiting is the one after document_start.
	writer.holdNext()
	client := rig.dial(t)
	writer.waitHeld(t)
	watching.Store(true)
	writer.onArm = sync.OnceFunc(func() { close(armed) })
	writer.release()
	subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)
	if queued := len(socket.queue); queued != 0 {
		t.Fatalf("the writer is held with %d frames on the hub's queue, want none: it was held before a frame the socket was sent", queued)
	}
	writer.release()
}

// awaitStreamed waits until the socket's stream queue holds n entries, the writer being held.
func awaitStreamed(t *testing.T, socket *liveSocket, n int, what string) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%s: %d entries on the socket's stream queue", what, n), func() bool { return len(socket.stream) == n })
}

// State table row 1: a subscription to a readable document is answered one document_start whose
// token, unsettled and version are the text read's, and nobody edits it, so its count is 0. The
// next frame of the subscription is the change a later edit makes, not a second start.
func TestADocumentViewAnswersASubscribeWithItsStart(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A watched document", "The watched text.")
	client := rig.dial(t)

	start := subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)
	requireDocumentState(t, "the start of doc-1", start.Token, start.Unsettled, start.Version,
		readDocumentText(t, rig.handler, issue.PrimaryArtifactID))
	requireEditors(t, "the start of doc-1", start.Editors, 0)

	rig.edit(t, issue.PrimaryArtifactID, "A later edit.\n")
	edited := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "doc-1's frame after its start", frame.Token, frame.Unsettled, frame.Version, edited)
}

// A view is refused with the code the text
// read of the same id refuses alice with, and no start: an id no artifact holds and a string that
// is no id ARTIFACT_TEXT_NOT_FOUND, a file NOT_DOCUMENT, a document the service cannot read the
// code documentErrorCode gives (a document holding an element this build does not know,
// DOC_NEWER_CONTENT). A subscribe carrying a resume, which the decoded LiveSubscribe keeps, is
// INVALID_FRAME: the view takes none. The socket's control subscription then reads its own frame
// of a change with no frame of a refused sub before it.
func TestADocumentViewRefusesWhatTheTextReadRefuses(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Refusals", "The control text.")
	control := issue.PrimaryArtifactID
	file := uploadVersions(t, rig.handler, "/api/v1/issues/"+issue.Key, "data.bin", "application/octet-stream", []byte("not a document")).ID
	newer := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "newer.md", "before\n").Artifact.ID
	if err := rig.documents.InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know into %s: %v", newer, err)
	}
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	refused := []string{}
	for _, refusal := range []struct {
		sub, what, artifactID, resume, want string
	}{
		{"missing", "an id no artifact holds", uuid.NewString(), "", apicode.ArtifactTextNotFound.V1Name()},
		{"no-id", "a string that is no id", "not-an-id", "", apicode.ArtifactTextNotFound.V1Name()},
		{"file", "a file", file, "", apicode.NotDocument.V1Name()},
		{"newer", "a document holding an element this build does not know", newer, "", apicode.DocNewerContent.V1Name()},
		{"resume", "a readable document, with a resume", control, `{"since":"1"}`, "INVALID_FRAME"},
	} {
		if refusal.resume == "" {
			if code := textReadRefusal(t, rig.handler, refusal.artifactID); code != refusal.want {
				t.Fatalf("the text read of %s refuses %s, want %s", refusal.what, code, refusal.want)
			}
		}
		client.send(t, liveSubscribe(refusal.sub, documentView(refusal.artifactID), refusal.resume))
		if got := awaitDocumentRefusal(t, client, refusal.sub); got.Code != refusal.want {
			t.Fatalf("a document view of %s is refused %+v, want %s", refusal.what, got, refusal.want)
		}
		refused = append(refused, refusal.sub)
	}

	rig.edit(t, control, "A change the control reads.\n")
	changed := readDocumentText(t, rig.handler, control)
	if frame := awaitDocumentFrame(t, client, "control"); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s; %v were refused and sent nothing", frame.Token, changed.Token, refused)
	}
}

// State table row 4a: a view member other than kind and artifact_id is ignored, as every client
// frame ignores a member it does not declare (decodeSocketClientFrame), so the view is served as
// one without it. The other views decode beside an artifact_id member of any type,
// which they do not read: an events view is started, and an agent view is answered what this
// deployment, with no agent relay, answers it.
func TestADocumentViewIgnoresAViewMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An unexpected member", "The watched text.")
	client := rig.dial(t)

	client.sendText(t, []byte(`{"type":"subscribe","sub":"doc-1","view":{"kind":"document","artifact_id":"`+
		issue.PrimaryArtifactID+`","unexpected":true}}`))
	start := awaitDocumentStart(t, client, "doc-1")
	requireDocumentState(t, "the start of a view with an undeclared member", start.Token, start.Unsettled, start.Version,
		readDocumentText(t, rig.handler, issue.PrimaryArtifactID))

	other := rig.dial(t)
	other.sendText(t, []byte(`{"type":"subscribe","sub":"events-1","view":{"kind":"events","artifact_id":42}}`))
	eventsStart(t, other, "events-1")
	other.sendText(t, []byte(`{"type":"subscribe","sub":"agent-1","view":{"kind":"agent","session_id":"`+
		uuid.NewString()+`","artifact_id":{"id":1}}}`))
	other.refusal(t, "agent-1", apicode.StreamUnavailable.V1Name())
}

// An API edit, with no room, changes the token, and the view
// sends a document frame whose token, unsettled and version are the text read's after the edit.
func TestADocumentViewSendsAFrameWhenItsTokenChanges(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An edited document", "The watched text.")
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)

	rig.edit(t, issue.PrimaryArtifactID, "An API edit, with no room.\n")
	edited := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	if edited.Token == start.Token {
		t.Fatalf("the edit left the token at %s", start.Token)
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the edit", frame.Token, frame.Unsettled, frame.Version, edited)
	requireEditors(t, "the frame of the edit", frame.Editors, 0)
}

// A comment's mark alone changes the token, not the markdown,
// and the view sends a document frame with the text read's new token.
func TestADocumentViewSendsAFrameWhenAMarkChangesItsToken(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A commented document", "The watched text.")
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", issue.PrimaryArtifactID)
	before := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)

	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Why watched?", "anchor": map[string]any{"artifact": "spec", "quote": "watched"},
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("comment on the quote: status=%d body=%s", created.Code, created.Body.String())
	}
	marked := readDocumentText(t, rig.handler, issue.PrimaryArtifactID)
	if marked.Markdown != before.Markdown || marked.Token == before.Token {
		t.Fatalf("the comment left markdown %q token %s from %q token %s, want the same markdown under a new token: a mark alone",
			marked.Markdown, marked.Token, before.Markdown, before.Token)
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the comment's mark", frame.Token, frame.Unsettled, frame.Version, marked)
}

// State table row 8: a wake whose read changed neither the token nor the count sends no frame. A
// browser types, so the text is unsettled; the settlement versions that same text, which moves
// the version and unsettled and neither value a frame is sent for, and the watch reads it and
// sends nothing; the next frame is the next real change's.
func TestADocumentViewSendsNoFrameForAReadThatChangedNothing(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A settled document", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	if joined.Token != start.Token {
		t.Fatalf("alice's editor joining moved the token from %s to %s", start.Token, joined.Token)
	}
	editor.appendParagraph(t, "Typed in the room.")
	editor.barrier(t)
	typed := readDocumentText(t, rig.handler, artifactID)
	if !typed.Unsettled {
		t.Fatalf("the typed text reads settled (version %s): the row needs unsettled text to settle", countText(typed.Version))
	}
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of alice's typing", frame.Token, frame.Unsettled, frame.Version, typed)

	if _, err := settleDocumentVersion(rig.database, rig.documents, artifactID, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("settle the typed text: %v", err)
	}
	settled := readDocumentText(t, rig.handler, artifactID)
	if settled.Token != typed.Token || settled.Unsettled {
		t.Fatalf("the settlement left token %s unsettled %t, want the typed text's token %s settled", settled.Token, settled.Unsettled, typed.Token)
	}
	rig.awaitWatchRead(t, artifactID, "the watch's read of the settlement")
	requireNoFrameUnread(t, client, "a read of the settlement, which changed neither the token nor the count")

	editor.appendParagraph(t, "Typed again.")
	editor.barrier(t)
	again := readDocumentText(t, rig.handler, artifactID)
	next := awaitDocumentFrame(t, client, "doc-1")
	if next.Token != again.Token {
		t.Fatalf("the frame after the settlement carries %s (version %s, unsettled %t), want the next change's %s: the settlement sent a frame",
			next.Token, countText(next.Version), next.Unsettled, again.Token)
	}
}

// An editor's join sends a frame with 1, its leave a frame
// with 0, each carrying the text read's token.
func TestADocumentViewSendsAFrameWhenItsEditorsChange(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An edited document", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	requireDocumentState(t, "the frame of alice's editor joining", joined.Token, joined.Unsettled, joined.Version,
		readDocumentText(t, rig.handler, artifactID))

	editor.closeAndWait(t)
	left := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor leaving", left.Editors, 0)
	requireDocumentState(t, "the frame of alice's editor leaving", left.Token, left.Unsettled, left.Version,
		readDocumentText(t, rig.handler, artifactID))
}

// With a lost notice, every notice of an edit is dropped on the
// subscriber's process, and the watch's reread brings the frame at its deadline,
// documentViewReread after the read before it, which the row moves the watch's fake clock to.
func TestADocumentViewRereadsWhenANoticeIsLost(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A lost notice", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)

	dropped := rig.dropNotices(t, artifactID)
	rig.edit(t, artifactID, "Written while every notice is lost.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	rig.awaitDroppedNotice(t, artifactID, dropped, "the edit's notice")
	requireNoFrameUnread(t, client, "an edit whose every notice was lost, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, edited)
}

// Section 4.1's R1 (a lost notice): with no room resident and every notice dropped, a prune and a
// re-append leave the head's version number as it was over new text, as
// docs' TestColdReadSeesTheNewContentAfterPruneAndReappend makes them, and the reread, which
// compares the whole stamp (docs.DocumentStamp) and not the version alone, brings the frame with
// the new text read's token at its deadline.
func TestADocumentViewRereadsAPruneAndReappendAtOneHead(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A pruned document", "one")
	artifactID := issue.PrimaryArtifactID
	ctx := context.Background()
	if err := rig.documents.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict %s: %v", artifactID, err)
	}
	versioned := docs.NewPgVersioned(rig.database)
	appendProofUpdate(t, versioned, artifactID, storedHead(t, versioned, artifactID), 101, "two\n")
	head := storedHead(t, versioned, artifactID)

	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireDocumentState(t, "the start", start.Token, start.Unsettled, start.Version, readDocumentText(t, rig.handler, artifactID))
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)

	dropped := rig.dropNotices(t, artifactID)
	if err := versioned.PruneAfter(ctx, artifactID, head-1, nil); err != nil {
		t.Fatalf("prune %s to %d: %v", artifactID, head-1, err)
	}
	appendProofUpdate(t, versioned, artifactID, head-1, 202, "three\n")
	if again := storedHead(t, versioned, artifactID); again != head {
		t.Fatalf("the re-append left the head at %d, want %d, where it stood", again, head)
	}
	rig.awaitDroppedNotice(t, artifactID, dropped, "the prune's notice")
	reappended := readDocumentText(t, rig.handler, artifactID)
	if reappended.Token == start.Token || !strings.Contains(reappended.Markdown, "three") {
		t.Fatalf("the text read after the re-append = %q token %s, want three under a token other than %s", reappended.Markdown, reappended.Token, start.Token)
	}
	requireNoFrameUnread(t, client, "a prune and a re-append whose every notice was lost, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, reappended)
}

// residentEditHold is how long the resident-room row holds this process's appends of the room's
// browser updates (docs.Service.HoldRoomPersistence): past the row's steps from the keystroke to
// the reread's frame, which the row checks, and short of the service shutdown's drain at the row's
// end (docs.ShutdownDrainBudget), which waits for the held append and fails the shutdown when its
// budget ends first. The hold has no release: an append already waiting keeps the deadline it read.
const residentEditHold = 5 * time.Second

// An edit this process's resident room
// took and has not stored yet moves neither the document's stamp nor any notice, and the reread
// renders the text again because the room moved since its last render. Alice's editor types into
// the room while every notice of the document is dropped and the room's appends are held, the
// held append and the settlement (Settle an hour) both past the row; the text read answers the
// typed text, unsettled, at the stamp that stood before the keystroke; the row moves the watch's
// clock to its reread, and the reread's frame carries the typed text's token, before any append
// or settlement.
func TestADocumentViewRereadsAResidentRoomsUnstoredEdit(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A resident room's edit", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	ctx := context.Background()
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	editor := connectBrowserPeer(t, rig.documents, artifactID)
	joined := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame of alice's editor joining", joined.Editors, 1)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)
	stamp, err := rig.documents.DocumentStamp(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stamp of %s: %v", artifactID, err)
	}

	rig.dropNotices(t, artifactID)
	if err := rig.documents.HoldRoomPersistence(artifactID, residentEditHold); err != nil {
		t.Fatalf("hold the room's appends of %s: %v", artifactID, err)
	}
	editor.appendParagraph(t, "Typed into the resident room.")
	editor.barrier(t)
	typed := readDocumentText(t, rig.handler, artifactID)
	if !typed.Unsettled || typed.Token == joined.Token {
		t.Fatalf("the text read after the keystroke answers token %s unsettled %t, want the typed text, unsettled, under a token other than %s",
			typed.Token, typed.Unsettled, joined.Token)
	}
	requireStampStands(t, rig.documents, artifactID, stamp, "before the reread")
	requireNoFrameUnread(t, client, "a keystroke the room holds unstored, its every notice dropped, before the reread")

	rereads.Set(reread)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the reread's frame", frame.Token, frame.Unsettled, frame.Version, typed)
	requireEditors(t, "the reread's frame", frame.Editors, 1)
	requireStampStands(t, rig.documents, artifactID, stamp, "once the reread's frame came, so the room's mark and not the stamp brought it")
}

// requireStampStands fails unless artifactID's stamp is still stamp: the room's held append has
// not landed.
func requireStampStands(t *testing.T, documents *docs.Service, artifactID string, stamp docs.DocumentStamp, what string) {
	t.Helper()
	now, err := documents.DocumentStamp(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the stamp of %s: %v", artifactID, err)
	}
	if now != stamp {
		t.Fatalf("the stamp of %s moved from %+v to %+v %s: the room's held append landed (residentEditHold %v ran out)", artifactID, stamp, now, what, residentEditHold)
	}
}

// storedHead is the head of artifactID's stored history.
func storedHead(t *testing.T, versioned *docs.PgVersioned, artifactID string) persistence.Version {
	t.Helper()
	head, err := versioned.Head(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the head of %s: %v", artifactID, err)
	}
	return head
}

// appendProofUpdate appends to artifactID's stored history the update a writer of client's makes
// from the history's state at through to markdown's tree, as a room stores a browser's update.
func appendProofUpdate(t *testing.T, versioned *docs.PgVersioned, artifactID string, through persistence.Version, client crdt.ClientID, markdown string) {
	t.Helper()
	ctx := context.Background()
	state, err := versioned.MaterializeAt(ctx, artifactID, through)
	if err != nil {
		t.Fatalf("read the state of %s at %d: %v", artifactID, through, err)
	}
	doc := crdt.New(crdt.WithClientID(client))
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("open the state of %s at %d: %v", artifactID, through, err)
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	before := doc.StateVector()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write %q: %v", markdown, err)
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(doc, before)); err != nil {
		t.Fatalf("append %q to %s: %v", markdown, artifactID, err)
	}
}

// State table row 13: the listener hub's LISTEN reconnecting wakes the watch, whose read sends a
// frame only for a change. A reconnect with nothing changed reads and sends nothing; an edit
// committed while the hub has no connection, whose notice reaches nobody, is read once the LISTEN
// stands again, and its frame is the subscription's next. No reread runs: the watch's clock is a
// fake the row never moves.
func TestADocumentViewReadsAgainAfterItsListenerReconnects(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A reconnecting listener", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)

	started := rig.reads.count(artifactID)
	rig.endDocumentListener(t)
	testwait.Receive(t, "the listener hub's LISTEN once it reconnected", rig.listening)
	rig.reads.awaitStarted(t, artifactID, started+1, "the watch's read once the listener reconnected")

	rig.listener.close()
	rig.endDocumentListener(t)
	rig.listener.awaitHeldDial(t)
	rig.edit(t, artifactID, "Written while the listener is down.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	requireNoFrameUnread(t, client, "an edit whose notice reached nobody, the listener being down")
	rig.listener.open()
	testwait.Receive(t, "the listener hub's LISTEN once its dial was let through", rig.listening)

	frame := awaitDocumentFrame(t, client, "doc-1")
	if frame.Token != edited.Token {
		t.Fatalf("doc-1's next frame carries %s, want the edit made while the listener was down (%s); a frame of the first reconnect, which changed nothing, would carry the start's %s",
			frame.Token, edited.Token, start.Token)
	}
	requireDocumentState(t, "the frame of the reconnect's read", frame.Token, frame.Unsettled, frame.Version, edited)
}

// State table row 14: the document's removal ends the subscription with an error frame
// ARTIFACT_TEXT_NOT_FOUND, the code the by-id text read answers a removed document with, and
// nothing after it, first with the removal's notice heard, then with no room resident and every
// notice of the document dropped, where the next reread ends it at its deadline. A document an
// earlier build's delete marked ends its subscription ARTIFACT_DELETED at the first read that
// finds the mark, and a new view of it is refused the same. The control subscription's frame of
// each later change comes with no frame of an ended sub before it.
func TestADocumentViewEndsWhenItsDocumentIsRemoved(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "A removed document", "The control text.")
	control := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	removed := emptyDocument(t, rig.handler, issue.Key, "Removed.md")
	subscribeDocument(t, client, "removed", removed.ID)
	removedDocument(t, rig.handler, removed.ID)
	if refusal := awaitDocumentRefusal(t, client, "removed"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the removal ended removed with %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	if code := textReadRefusal(t, rig.handler, removed.ID); code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the text read of the removed document refuses %s, want ARTIFACT_TEXT_NOT_FOUND", code)
	}
	client.send(t, liveSubscribe("already-removed", documentView(removed.ID), ""))
	if refusal := awaitDocumentRefusal(t, client, "already-removed"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("a new view of the removed document answered %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	rig.edit(t, control, "A change after the removal.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}

	unheard := emptyDocument(t, rig.handler, issue.Key, "Unheard.md")
	subscribeDocument(t, client, "unheard", unheard.ID)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedCountAt(t, "the rereads of the control's watch and the unheard document's", reread, 2)
	if err := rig.documents.Evict(context.Background(), unheard.ID); err != nil {
		t.Fatalf("evict %s: %v", unheard.ID, err)
	}
	rig.dropNotices(t, unheard.ID)
	removedDocument(t, rig.handler, unheard.ID)
	requireNoFrameUnread(t, client, "a removal whose every notice was dropped, before the reread")
	rereads.Set(reread)
	if refusal := awaitDocumentRefusal(t, client, "unheard"); refusal.Code != apicode.ArtifactTextNotFound.V1Name() {
		t.Fatalf("the reread ended unheard with %+v, want ARTIFACT_TEXT_NOT_FOUND", refusal)
	}
	rig.edit(t, control, "A change after the unheard removal.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}

	marked := emptyDocument(t, rig.handler, issue.Key, "Marked.md")
	subscribeDocument(t, client, "marked", marked.ID)
	markDeleted(t, rig.database, marked.ID, 1)
	rig.wakeWatch(t, marked.ID)
	if refusal := awaitDocumentRefusal(t, client, "marked"); refusal.Code != apicode.ArtifactDeleted.V1Name() {
		t.Fatalf("the read that found the mark ended marked with %+v, want ARTIFACT_DELETED", refusal)
	}
	client.send(t, liveSubscribe("already-marked", documentView(marked.ID), ""))
	if refusal := awaitDocumentRefusal(t, client, "already-marked"); refusal.Code != apicode.ArtifactDeleted.V1Name() {
		t.Fatalf("a new view of the marked document answered %+v, want ARTIFACT_DELETED", refusal)
	}
	rig.edit(t, control, "A change after the mark.\n")
	if frame, changed := awaitDocumentFrame(t, client, "control"), readDocumentText(t, rig.handler, control); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}
}

// State table row 15: a read that fails, which is no answer about the document, sends nothing,
// and the next wake reads again and sends the change the failed read missed.
func TestADocumentViewSendsNothingForAFailedReread(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A failing read", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)

	rig.reads.fail(artifactID, errors.New("injected: the document view's read fails"))
	rig.edit(t, artifactID, "Written while the reads fail.\n")
	edited := readDocumentText(t, rig.handler, artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's failed read of the edit")
	requireNoFrameUnread(t, client, "a failed read")

	rig.reads.fail(artifactID, nil)
	rig.wakeWatch(t, artifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the read after the failed one", frame.Token, frame.Unsettled, frame.Version, edited)
}

// The socket's writer and the watch's reads are each held
// by a server field only tests set. The count sent as 0 is read as 1, and doc-1 waits ready on the
// stream; the undo commits and its notice reaches the process, which wakes the watch, whose read is
// held. The writer is released and sends nothing, since a wake reached the watch after the read of
// 1; the read is released, reads 0, the count last sent, and sends nothing. The next frame is that
// of a later real change.
func TestADocumentViewSendsNoFrameForAChangeUndoneBeforeItsSend(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "An undone join", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read alice's editor")
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's editor")

	rig.reads.hold(artifactID)
	editor.closeAndWait(t)
	rig.awaitEditorCount(t, artifactID, 0, "alice's editor gone")
	rig.reads.awaitHeld(t, artifactID, "the watch's read the notice of alice's leave woke")

	writer.holdNext()
	writer.release()
	writer.waitHeld(t)
	requireNoFrameUnread(t, client, "the writer's turn at doc-1 once a wake reached its watch after the read of 1")

	rig.reads.release(artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's leave")
	writer.release()
	requireNoFrameUnread(t, client, "the read of 0, the count last sent")

	rig.edit(t, artifactID, "A later real change.\n")
	later := readDocumentText(t, rig.handler, artifactID)
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the frame of the later change", frame.Token, frame.Unsettled, frame.Version, later)
	requireEditors(t, "the frame of the later change", frame.Editors, 0)
}

// The socket's writer is held, the count is read as 1;
// the undo commits while its notice is held back at the process (the drop hook takes it); the
// writer is released and sends 1, the values as the process last read them; the notice is let
// through, but it was dropped, so the reread brings the undo as its own frame, 0, at its deadline.
func TestADocumentViewSendsTheUndoAsItsOwnFrameWhenItsNoticeComesLate(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "A late undo", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	start := subscribeDocument(t, client, "doc-1", artifactID)
	requireEditors(t, "the start", start.Editors, 0)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedAt(t, "the watch's reread", reread)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	editor := connectBrowserPeer(t, rig.documents, artifactID)
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read alice's editor")
	rig.awaitWatchRead(t, artifactID, "the watch's read of alice's editor")

	dropped := rig.dropNotices(t, artifactID)
	editor.closeAndWait(t)
	rig.awaitEditorCount(t, artifactID, 0, "alice's editor gone")
	rig.awaitDroppedNotice(t, artifactID, dropped, "the notice of alice's leave")

	writer.release()
	one := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the frame the released writer sent", one.Editors, 1)
	if one.Token != start.Token {
		t.Fatalf("the frame the released writer sent carries %s, want the start's %s", one.Token, start.Token)
	}

	rig.passNotices(t, artifactID)
	requireNoFrameUnread(t, client, "the undo's notice let through after it was dropped, before the reread")
	rereads.Set(reread)
	zero := awaitDocumentFrame(t, client, "doc-1")
	requireEditors(t, "the reread's frame of the undo", zero.Editors, 0)
}

// State table row 16: two changes while the socket is behind send one frame, with the newest
// state. The writer held, the first change marks doc-1 ready once on the stream; the second
// writes the newer state into its slot and queues nothing more; the released writer sends the
// newest state alone, and the next frame is a third change's.
func TestADocumentViewSendsTheNewestStateToASocketBehind(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	writer := newIdleWriterHold(t)
	rig.served.liveWriterBeforePick = writer.beforePick
	issue := createInteractionIssue(t, rig.handler, "TEST", "A socket behind", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	client := rig.dial(t)
	subscribeDocument(t, client, "doc-1", artifactID)
	socket := rig.socket(t)
	holdWriterIdle(t, client, socket, writer)

	rig.edit(t, artifactID, "The first change.\n")
	awaitStreamed(t, socket, 1, "doc-1 ready once the watch read the first change")
	rig.edit(t, artifactID, "The second change.\n")
	newest := readDocumentText(t, rig.handler, artifactID)
	rig.awaitWatchRead(t, artifactID, "the watch's read of the second change")
	if queued := len(socket.stream); queued != 1 {
		t.Fatalf("the stream queue holds %d entries once the watch read both changes, want doc-1's one: a subscription queues no frame value, it marks itself ready once", queued)
	}

	writer.release()
	frame := awaitDocumentFrame(t, client, "doc-1")
	requireDocumentState(t, "the one frame of the two changes", frame.Token, frame.Unsettled, frame.Version, newest)

	rig.edit(t, artifactID, "The third change.\n")
	third := readDocumentText(t, rig.handler, artifactID)
	if next := awaitDocumentFrame(t, client, "doc-1"); next.Token != third.Token {
		t.Fatalf("the frame after the newest carries %s, want the third change's %s: the two changes sent a second frame", next.Token, third.Token)
	}
}

// State table row 17: an unsubscribed sub is sent nothing more, and a document's watch ends with
// its last subscription. Two subs of one document share one watch: one reread armed for it beside
// the control document's. With one unsubscribed the other still gets the document's frames; with
// both unsubscribed the watch's reread is disarmed, and the control subscription's frame of a
// change comes with no frame of either before it.
func TestADocumentViewUnsubscribedSendsNothingMore(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(documentViewEpoch)
	rig := newDocumentViewRig(t, rereads)
	issue := createInteractionIssue(t, rig.handler, "TEST", "An unsubscribed view", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	control := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "control.md", "The control text.\n").Artifact.ID
	client := rig.dial(t)
	subscribeDocument(t, client, "a", artifactID)
	subscribeDocument(t, client, "a2", artifactID)
	subscribeDocument(t, client, "control", control)
	reread := documentViewEpoch.Add(documentViewReread)
	rereads.AwaitArmedCountAt(t, "the rereads of the two watched documents", reread, 2)
	if armed := rereads.Armed(); len(armed) != 2 {
		t.Fatalf("%d rereads armed for two documents, %v; want one watch for each: a and a2 share one", len(armed), armed)
	}

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "a"})
	rig.edit(t, artifactID, "Seen by a2 alone.\n")
	seen := readDocumentText(t, rig.handler, artifactID)
	if frame := awaitDocumentFrame(t, client, "a2"); frame.Token != seen.Token {
		t.Fatalf("a2's frame carries %s, want %s", frame.Token, seen.Token)
	}

	client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "a2"})
	waitUntil(t, "the document's watch to end with its last subscription, disarming its reread", func() bool {
		return len(rereads.Armed()) == 1
	})
	rig.edit(t, artifactID, "Seen by nobody.\n")
	rig.edit(t, control, "Seen by the control.\n")
	changed := readDocumentText(t, rig.handler, control)
	if frame := awaitDocumentFrame(t, client, "control"); frame.Token != changed.Token {
		t.Fatalf("the control's frame carries %s, want %s", frame.Token, changed.Token)
	}
}

// State table row 18: an edit that commits while the view starts is in the start or in a frame
// after it. Rounds of a subscribe racing an API edit, with no reread to repair a missed notice
// (the watch's clock is a fake the row never moves); then the first read of a fresh watch held at
// its head while an edit commits.
func TestADocumentViewMissesNoChangeThatRacesItsStart(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, clocktest.New(documentViewEpoch))
	issue := createInteractionIssue(t, rig.handler, "TEST", "A racing start", "The watched text.")
	artifactID := issue.PrimaryArtifactID
	held := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "held.md", "The held text.\n").Artifact.ID
	client := rig.dial(t)
	var edits sync.WaitGroup
	testcleanup.Add(t, edits.Wait)

	const rounds = 8
	for round := range rounds {
		sub := "race-" + strconv.Itoa(round)
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
			insertAtEnd(fmt.Sprintf("Round %d.\n", round)), "alice")
		edited := make(chan *httptest.ResponseRecorder, 1)
		edits.Add(1)
		go func() {
			defer edits.Done()
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			edited <- response
		}()
		client.send(t, liveSubscribe(sub, documentView(artifactID), ""))
		start := awaitDocumentStart(t, client, sub)
		if response := testwait.Receive(t, "the edit of round "+strconv.Itoa(round), edited); response.Code != http.StatusOK {
			t.Fatalf("round %d's edit: status=%d body=%s", round, response.Code, response.Body.String())
		}
		after := readDocumentText(t, rig.handler, artifactID)
		if start.Token != after.Token {
			if frame := awaitDocumentFrame(t, client, sub); frame.Token != after.Token {
				t.Fatalf("round %d: %s started at %s and its next frame carries %s, want the edit's %s", round, sub, start.Token, frame.Token, after.Token)
			}
		}
		client.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: sub})
	}

	rig.reads.hold(held)
	client.send(t, liveSubscribe("held", documentView(held), ""))
	rig.reads.awaitHeld(t, held, "the first read of the held document's watch")
	rig.edit(t, held, "Written while the first read waits.\n")
	after := readDocumentText(t, rig.handler, held)
	rig.reads.release(held)
	if start := awaitDocumentStart(t, client, "held"); start.Token != after.Token {
		if frame := awaitDocumentFrame(t, client, "held"); frame.Token != after.Token {
			t.Fatalf("held started at %s and its next frame carries %s, want the edit's %s", start.Token, frame.Token, after.Token)
		}
	}
}

// Section 4.2, "Every refusal of the view": each state-table row that refuses reads a code
// contracts.LiveDocumentRefusalCodes holds: rows 2 to 5 at the subscribe, and row 14 once the
// document is removed and once an earlier build's delete mark is found on it.
func TestADocumentViewRefusesOnlyWithItsContractCodes(t *testing.T) {
	t.Parallel()
	rig := newDocumentViewRig(t, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "The contract's codes", "The control text.")
	control := issue.PrimaryArtifactID
	file := uploadVersions(t, rig.handler, "/api/v1/issues/"+issue.Key, "data.bin", "application/octet-stream", []byte("not a document")).ID
	newer := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "newer.md", "before\n").Artifact.ID
	if err := rig.documents.InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know into %s: %v", newer, err)
	}
	client := rig.dial(t)
	subscribeDocument(t, client, "control", control)

	codes := map[string]string{}
	for _, refusal := range []struct{ row, sub, artifactID, resume string }{
		{"row 2, an id no artifact holds", "missing", uuid.NewString(), ""},
		{"row 2, a string that is no id", "no-id", "not-an-id", ""},
		{"row 3, a file", "file", file, ""},
		{"row 4, a resume", "resume", control, `{"since":"1"}`},
		{"row 5, a document the service cannot read", "newer", newer, ""},
	} {
		client.send(t, liveSubscribe(refusal.sub, documentView(refusal.artifactID), refusal.resume))
		codes[refusal.row] = awaitDocumentRefusal(t, client, refusal.sub).Code
	}
	removed := emptyDocument(t, rig.handler, issue.Key, "Removed.md")
	subscribeDocument(t, client, "removed", removed.ID)
	removedDocument(t, rig.handler, removed.ID)
	codes["row 14, the document removed"] = awaitDocumentRefusal(t, client, "removed").Code
	marked := emptyDocument(t, rig.handler, issue.Key, "Marked.md")
	subscribeDocument(t, client, "marked", marked.ID)
	markDeleted(t, rig.database, marked.ID, 1)
	rig.wakeWatch(t, marked.ID)
	codes["row 14, the document an earlier build's delete marked"] = awaitDocumentRefusal(t, client, "marked").Code

	for row, code := range codes {
		if !slices.Contains(contracts.LiveDocumentRefusalCodes, code) {
			t.Errorf("%s refuses %s, which contracts.LiveDocumentRefusalCodes %v does not hold", row, code, contracts.LiveDocumentRefusalCodes)
		}
	}
}
