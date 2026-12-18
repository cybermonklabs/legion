package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rig and the helpers of the document view's rows (live_document_test.go).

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
