package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The marks that come while an inbox view reads (inboxTakesMark). These tests hold one reader's
// read once its statement has run and before the hub keeps its answer (gateReads), so a write the
// test makes meanwhile commits after the read's snapshot: the rows the read answers, and the sets
// it keeps, do not hold it. The rig's other view, which keeps the mark intake's feed up before the
// held reader's view stands, sees no project the writes touch, so it never reads, and the clock
// moves for the held reader's view alone.

// inboxReadGate holds each read of one reader's inbox views (hold) until the test releases it,
// and tells the test of each read the hub has ended (ended): its answer and sets kept, and whether
// the view reads again decided.
type inboxReadGate struct {
	held  chan inboxHeldRead
	ended chan listViewKey

	mu     sync.Mutex
	reader string
}

// inboxHeldRead is one read the gate holds: its view's key, and the release it waits for.
type inboxHeldRead struct {
	view    listViewKey
	release chan struct{}
}

// gateReads puts a gate between the rig's inbox kind and its read, before any view stands, and
// answers it.
func (rig *inboxViewRig) gateReads() *inboxReadGate {
	gate := &inboxReadGate{held: make(chan inboxHeldRead, 16), ended: make(chan listViewKey, 256)}
	hub := rig.served.listHub
	kind := hub.kinds[inboxLiveView]
	read := kind.read
	kind.read = func(ctx context.Context, view *listView) (listViewAnswer, error) {
		answer, err := read(ctx, view)
		gate.mu.Lock()
		held := view.reader == gate.reader
		gate.mu.Unlock()
		if !held {
			return answer, err
		}
		release := make(chan struct{})
		gate.held <- inboxHeldRead{view: view.key, release: release}
		select {
		case <-release:
			return answer, err
		case <-ctx.Done():
			return listViewAnswer{}, ctx.Err()
		}
	}
	hub.kinds[inboxLiveView] = kind
	observe := hub.observe
	hub.observe = func(note listHubNote) {
		observe(note)
		if note.what == "read end" {
			offerNote(gate.ended, note.view)
		}
	}
	return gate
}

// hold holds every read of login's inbox views from now on; an empty login holds none.
func (gate *inboxReadGate) hold(login string) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.reader = ""
	if login != "" {
		gate.reader = listReader(inboxPerson(login))
	}
}

// next is the next read the gate holds. Its one bound is the test binary's deadline.
func (gate *inboxReadGate) next(t *testing.T, what string) inboxHeldRead {
	t.Helper()
	return testwait.Receive(t, what, gate.held)
}

// release lets read go on and waits until the hub has ended it. No other read runs meanwhile.
func (gate *inboxReadGate) release(t *testing.T, read inboxHeldRead) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-gate.ended:
		default:
			drained = true
		}
	}
	close(read.release)
	for {
		if testwait.Receive(t, "the hub's end of the released read", gate.ended) == read.view {
			return
		}
	}
}

// inboxViewOf is login's inbox view, with the hub's lock held, nil for none.
func (rig *inboxViewRig) inboxViewOf(login string) *listView {
	reader := listReader(inboxPerson(login))
	for _, view := range rig.served.listHub.views {
		if view.kind == inboxLiveView && view.reader == reader {
			return view
		}
	}
	return nil
}

// readsAgain reports whether login's inbox view, whose read has ended, is marked: whether it reads
// again.
func (rig *inboxViewRig) readsAgain(t *testing.T, login string) bool {
	t.Helper()
	hub := rig.served.listHub
	hub.mu.Lock()
	defer hub.mu.Unlock()
	view := rig.inboxViewOf(login)
	if view == nil || view.reading {
		t.Fatalf("%s's inbox view is %+v, want one whose read has ended", login, view)
	}
	return view.marked
}

// readAgain moves the clock to the moment login's marked inbox view is due, once the worker has
// armed its read there, and answers the delta that read sends conn's sub.
func (rig *inboxViewRig) readAgain(t *testing.T, login string, conn *fakeLiveConn, sub string) DeliveryLiveDelta {
	t.Helper()
	hub := rig.served.listHub
	hub.mu.Lock()
	var at time.Time
	due := false
	if view := rig.inboxViewOf(login); view != nil {
		at, due = view.dueAt(hub.kinds[inboxLiveView].floor)
	}
	hub.mu.Unlock()
	if !due {
		t.Fatalf("%s's inbox view is due at no moment, want its marked read", login)
	}
	rig.clock.AwaitArmedAt(t, login+"'s inbox view's read again", at)
	rig.clock.Set(at)
	return listDelta(t, conn, sub)
}

// inboxRowOf is the row of ask id among rows, each an Inbox row's JSON, decoded.
func inboxRowOf(t *testing.T, rows []json.RawMessage, id string) map[string]any {
	t.Helper()
	for _, raw := range rows {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode an Inbox row %s: %v", raw, err)
		}
		if row["id"] == id {
			return row
		}
	}
	t.Fatalf("no row of ask %s among %d rows", id, len(rows))
	return nil
}

// snapshotRows is each row of an inbox view's snapshot.
func snapshotRows(t *testing.T, snapshot DeliveryLiveSnapshot) []json.RawMessage {
	t.Helper()
	var body struct {
		Asks []json.RawMessage `json:"asks"`
	}
	if err := json.Unmarshal(snapshot.Body, &body); err != nil {
		t.Fatalf("decode an inbox view's snapshot %s: %v", snapshot.Body, err)
	}
	return body.Asks
}

// routeRows is each row of login's Inbox as GET /api/v1/inbox answers it with the display trees
// on, as an inbox view reads it.
func routeRows(t *testing.T, handler http.Handler, login string) []json.RawMessage {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, "/api/v1/inbox", nil, login)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireStatus(t, "GET /api/v1/inbox with Dispatch-Trees: 1 as "+login, response, http.StatusOK)
	var rows []json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s's Inbox %s: %v", login, response.Body.String(), err)
	}
	return rows
}

// repliesOf is how many replies an Inbox row's thread holds.
func repliesOf(t *testing.T, row map[string]any) int {
	t.Helper()
	thread, _ := row["thread"].(map[string]any)
	replies, held := thread["replies"].([]any)
	if !held {
		t.Fatalf("the row of ask %v holds no thread's replies: %v", row["id"], row)
	}
	return len(replies)
}

// requireRouteRow fails unless the delta upserts ask id's row as the route answers it to login,
// with its reply.
func requireRouteRow(t *testing.T, what string, handler http.Handler, login string, delta DeliveryLiveDelta, id string) {
	t.Helper()
	sent := inboxRowOf(t, delta.Items["asks"].Upsert, id)
	route := inboxRowOf(t, routeRows(t, handler, login), id)
	if repliesOf(t, sent) != 1 {
		t.Errorf("%s: the row of ask %s holds %d replies, want the reply", what, id, repliesOf(t, sent))
	}
	if !reflect.DeepEqual(sent, route) {
		t.Errorf("%s: the view sends ask %s's row\n%#v\nwant the route's\n%#v", what, id, sent, route)
	}
}

// subscribeHeld subscribes conn's sub to login's inbox view, whose first read the gate holds, and
// answers that held read: the view's snapshot comes once it is released.
func (rig *inboxViewRig) subscribeHeld(t *testing.T, gate *inboxReadGate, conn *fakeLiveConn, login, sub string) inboxHeldRead {
	t.Helper()
	gate.hold(login)
	if !rig.served.listHub.Subscribe(t.Context(), conn, inboxPerson(login), liveSubscribe(sub, inboxView(), "")) {
		t.Fatalf("subscribe %s to %s's inbox view: refused", sub, login)
	}
	return gate.next(t, login+"'s first read")
}

// Marks that come while an inbox view reads, of events that cannot move a row of it for its
// reader, read it no more: another reader's snooze of a listed ask and an ask opened in a project
// the reader does not see, while the view's first read runs, which keeps no sets before it ends,
// and while a later read runs, the view holding the first read's sets. Each held read ends with
// the view marked by nothing, and the reader's count of reads is the held reads alone.
func TestMarksDuringAnInboxReadThatCannotMoveItsRowsReadItNoMore(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	gate := rig.gateReads()
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember, inboxOther)
	createInboxProject(t, handler, "TEST", inboxReader)
	listed := openAskAs(t, handler, createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Listed work"}), "session-a", "Ship it?")
	createInboxProject(t, handler, "HID", inboxOther)
	hidden := createInboxIssue(t, handler, inboxOther, map[string]any{"project": "HID", "title": "Hidden work"})
	// TEST's list names the other reader, who snoozes its ask; neither project is the member's.
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookAdd, Project: "TEST", Kind: "person", Principal: inboxOther})
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookVisibility, Project: "TEST", Visibility: model.ProjectPrivate})
	accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookVisibility, Project: "HID", Visibility: model.ProjectPrivate})
	rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxMember), "m")
	rig.settle(t)

	snoozes := 0
	others := func(t *testing.T, during string) {
		t.Helper()
		snoozes++
		until := time.Now().Add(time.Duration(snoozes) * 24 * time.Hour).UTC().Format(time.RFC3339)
		rig.marksOf(t, "another reader's snooze during "+during, func() {
			requireStatus(t, "snooze the listed ask as another reader", dispatchRequest(t, handler, http.MethodPut,
				"/api/v1/me/asks/"+listed+"/snooze", map[string]any{"snoozed_until": until}, inboxOther), http.StatusOK)
		})
		rig.marksOf(t, "an ask opened in a project the reader does not see during "+during, func() {
			openAskAs(t, handler, hidden, "session-hidden", "Hidden question during "+during+"?")
		})
	}

	conn := newFakeLiveConn()
	held := rig.subscribeHeld(t, gate, conn, inboxReader, "i")
	others(t, "the first read")
	gate.release(t, held)
	listSnapshot(t, conn, "i")
	if rig.readsAgain(t, inboxReader) {
		t.Fatal("the reader's first read ended with its view marked by events that cannot move its rows, want no read after it")
	}
	if got := rig.readsOf(t, inboxReader); got != 1 {
		t.Errorf("the reader's view read %d times, want its first read alone", got)
	}

	rig.clock.Advance(listInboxFloor)
	before := rig.readsOf(t, inboxReader)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	if marked, _ := rig.marksOf(t, "the reader's own snooze", func() {
		requireStatus(t, "snooze the listed ask as the reader", dispatchRequest(t, handler, http.MethodPut,
			"/api/v1/me/asks/"+listed+"/snooze", map[string]any{"snoozed_until": future}, inboxReader), http.StatusOK)
	}); marked != 1 {
		t.Fatalf("the reader's own snooze marked %d views, want the reader's", marked)
	}
	rig.passQuiet(t)
	held = gate.next(t, "the read the reader's own snooze asked for")
	others(t, "a later read")
	gate.release(t, held)
	listDelta(t, conn, "i")
	if rig.readsAgain(t, inboxReader) {
		t.Fatal("the read the reader's snooze asked for ended with its view marked by events that cannot move its rows, want no read after it")
	}
	if got := rig.readsOf(t, inboxReader); got != before+1 {
		t.Errorf("the reader's view read %d times since its snooze, want the one read the snooze asked for", got-before)
	}
}

// An event that comes while an inbox view reads, of an ask that read lists and the view's last
// read did not, reads the view again once that read ends, and the view comes to the route's row:
// a reply to an ask the view's first read lists, which keeps no sets before it ends, and a reply
// to an ask opened since, which the read its opening asked for lists for the first time. Each held
// read's statement ran before the reply committed, so the row that read sends has no reply, and
// the read after it sends the reply.
func TestAMarkDuringAnInboxReadOfAnAskThatReadListsReadsTheViewAgain(t *testing.T) {
	t.Parallel()
	rig := newInboxViewRig(t, testServerOptions{})
	gate := rig.gateReads()
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember)
	createInboxProject(t, handler, "TEST", inboxReader)
	first := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "First work"})
	firstAsk := openAskAs(t, handler, first, "session-a", "Which transport?")
	later := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Later work"})
	// TEST is the reader's alone, so no write below moves the member's rows.
	accessChange(t, handler, inboxReader, accessHookInput{Op: accessHookVisibility, Project: "TEST", Visibility: model.ProjectPrivate})
	rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxMember), "m")
	rig.settle(t)

	conn := newFakeLiveConn()
	held := rig.subscribeHeld(t, gate, conn, inboxReader, "i")
	rig.marksOf(t, "a reply to the first ask", func() {
		replyToAskAs(t, handler, first, firstAsk, "session-replier", "A reply the first read missed.")
	})
	gate.release(t, held)
	if replies := repliesOf(t, inboxRowOf(t, snapshotRows(t, listSnapshot(t, conn, "i")), firstAsk)); replies != 0 {
		t.Fatalf("the held first read sends the first ask with %d replies, want none: its statement ran before the reply", replies)
	}
	if !rig.readsAgain(t, inboxReader) {
		t.Fatal("the reader's first read ended with its view marked by nothing, want a read again for the reply to an ask it lists")
	}
	gate.hold("")
	requireRouteRow(t, "after the first read", handler, inboxReader, rig.readAgain(t, inboxReader, conn, "i"), firstAsk)
	if got := rig.readsOf(t, inboxReader); got != 2 {
		t.Errorf("the reader's view read %d times, want its first read and the read after it", got)
	}

	rig.clock.Advance(listInboxFloor)
	before := rig.readsOf(t, inboxReader)
	gate.hold(inboxReader)
	var laterAsk string
	if marked, _ := rig.marksOf(t, "an ask opened in the reader's project", func() {
		laterAsk = openAskAs(t, handler, later, "session-b", "Which release?")
	}); marked != 1 {
		t.Fatalf("the ask's opening marked %d views, want the reader's", marked)
	}
	rig.passQuiet(t)
	held = gate.next(t, "the read the opened ask asked for")
	rig.marksOf(t, "a reply to the opened ask", func() {
		replyToAskAs(t, handler, later, laterAsk, "session-replier", "A reply the read missed.")
	})
	gate.release(t, held)
	if replies := repliesOf(t, inboxRowOf(t, listDelta(t, conn, "i").Items["asks"].Upsert, laterAsk)); replies != 0 {
		t.Fatalf("the held read sends the opened ask with %d replies, want none: its statement ran before the reply", replies)
	}
	if !rig.readsAgain(t, inboxReader) {
		t.Fatal("the read the opened ask asked for ended with its view marked by nothing, want a read again for the reply to the ask it lists")
	}
	gate.hold("")
	requireRouteRow(t, "after the read the opened ask asked for", handler, inboxReader, rig.readAgain(t, inboxReader, conn, "i"), laterAsk)
	if rig.readsAgain(t, inboxReader) {
		t.Error("the read after the reply ended with its view marked, want the view at rest")
	}
	if got := rig.readsOf(t, inboxReader); got != before+2 {
		t.Errorf("the reader's view read %d times since the ask opened, want the held read and the read after it", got-before)
	}
}
