//go:build (multiprocess || twobuild) && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type roomProofBrowser struct {
	doc        *crdt.Doc
	artifactID string
	conn       *gws.Conn
	writes     sync.Mutex
	mu         sync.Mutex
	trace      []traceFrame
	awareness  map[uint64][]json.RawMessage
	changed    chan struct{}
	ended      chan struct{}
	readErr    error
	scope      string
}

func openRoomProofBrowser(t *testing.T, process *dispatchProcess, artifactID, login, query, token, scope string) *roomProofBrowser {
	t.Helper()
	address, err := url.Parse(process.documentURL(artifactID))
	if err != nil {
		t.Fatalf("parse the document browser's address: %v", err)
	}
	if query != "" {
		address.RawQuery = strings.TrimPrefix(query, "?")
	}
	conn, response, err := gws.DefaultDialer.DialContext(testwait.Context(t), address.String(), asUser(login))
	if err != nil {
		t.Fatalf("open %s's document browser: response=%v: %v", login, response, err)
	}
	browser := &roomProofBrowser{doc: crdt.New(), artifactID: artifactID, conn: conn,
		awareness: make(map[uint64][]json.RawMessage), changed: make(chan struct{}), ended: make(chan struct{})}
	t.Cleanup(func() { _ = conn.Close(); <-browser.ended })
	go browser.read()
	browser.write(t, roomMessageAuth, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(roomAuthToken)
		e.WriteVarString(token)
	}))
	browser.write(t, roomMessageSync, ygsync.EncodeSyncStep1(browser.doc))
	browser.await(t, "the room to authenticate and synchronize the browser", func() bool {
		if browser.scope == "" {
			return false
		}
		for _, frame := range browser.trace {
			if !frame.sent && frame.frame.kind == roomMessageSync && frame.frame.syncKind == ygsync.MsgSyncStep2 {
				return true
			}
		}
		return false
	})
	if browser.scope != scope {
		t.Fatalf("the document browser is admitted %q, want %q", browser.scope, scope)
	}
	return browser
}

func currentRoomProofBrowser(t *testing.T, process *dispatchProcess, artifactID, login string) *roomProofBrowser {
	t.Helper()
	return openRoomProofBrowser(t, process, artifactID, login, "", strconv.Itoa(pmdoc.SchemaVersion()), "read-write")
}

func currentRoomProofBrowserWithScope(t *testing.T, process *dispatchProcess, artifactID, login, scope string) *roomProofBrowser {
	t.Helper()
	return openRoomProofBrowser(t, process, artifactID, login, "", strconv.Itoa(pmdoc.SchemaVersion()), scope)
}

func (b *roomProofBrowser) frame(kind uint64, body []byte) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(b.artifactID)
		e.WriteVarUint(kind)
		e.WriteRaw(body)
	})
}

func (b *roomProofBrowser) send(kind uint64, body []byte) (int, error) {
	message := b.frame(kind, body)
	frame, err := readRoomFrame(message)
	if err != nil {
		return 0, err
	}
	b.writes.Lock()
	defer b.writes.Unlock()
	b.mu.Lock()
	status := 0
	for _, previous := range b.trace {
		if previous.sent && previous.frame.answeredWithStatus() {
			status++
		}
	}
	b.trace = append(b.trace, traceFrame{sent: true, frame: frame})
	b.signalLocked()
	b.mu.Unlock()
	return status, b.conn.WriteMessage(gws.BinaryMessage, message)
}

func (b *roomProofBrowser) write(t *testing.T, kind uint64, body []byte) int {
	t.Helper()
	status, err := b.send(kind, body)
	if err != nil {
		t.Fatalf("send a document browser frame: %v", err)
	}
	return status
}

func (b *roomProofBrowser) read() {
	defer close(b.ended)
	for {
		_, message, err := b.conn.ReadMessage()
		if err != nil {
			b.mu.Lock()
			b.readErr = err
			b.signalLocked()
			b.mu.Unlock()
			return
		}
		frame, err := readRoomFrame(message)
		var reply []byte
		if err == nil && frame.kind == roomMessageSync {
			d := encoding.NewDecoder(message)
			_, _ = d.ReadVarString()
			_, _ = d.ReadVarUint()
			reply, err = ygsync.ApplySyncMessage(b.doc, d.RemainingBytes(), nil)
		}
		b.mu.Lock()
		if err != nil {
			b.readErr = err
			b.signalLocked()
			b.mu.Unlock()
			_ = b.conn.Close()
			return
		}
		b.trace = append(b.trace, traceFrame{frame: frame})
		if frame.kind == roomMessageAuth && frame.scope != "" {
			b.scope = frame.scope
		}
		if frame.kind == roomMessageAwareness {
			d := encoding.NewDecoder(message)
			_, _ = d.ReadVarString()
			_, _ = d.ReadVarUint()
			payload, _ := d.ReadVarBytes()
			states := encoding.NewDecoder(payload)
			n, _ := states.ReadVarUint()
			for range n {
				client, _ := states.ReadVarUint()
				_, _ = states.ReadVarUint()
				state, _ := states.ReadVarString()
				b.awareness[client] = append(b.awareness[client], json.RawMessage(state))
			}
		}
		b.signalLocked()
		b.mu.Unlock()
		if frame.kind == roomMessageSync && frame.syncKind == ygsync.MsgSyncStep1 && reply != nil {
			if _, err := b.send(roomMessageSync, reply); err != nil {
				_ = b.conn.Close()
				return
			}
		}
	}
}

func (b *roomProofBrowser) signalLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *roomProofBrowser) await(t *testing.T, what string, ready func() bool) {
	t.Helper()
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if ready() {
			return "observed", true, b.changed
		}
		if b.readErr != nil {
			t.Fatalf("%s: document socket ended: %v", what, b.readErr)
		}
		return fmt.Sprintf("%d document frames", len(b.trace)), false, b.changed
	})
}

func (b *roomProofBrowser) append(t *testing.T, marker string) {
	t.Helper()
	b.acknowledge(t, marker, b.sendAppend(t, marker))
}

func (b *roomProofBrowser) sendAppend(t *testing.T, marker string) int {
	t.Helper()
	fragment := b.doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(b.doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: marker}}})
		changeErr = pmdoc.Update(txn, fragment, tree)
	})
	if changeErr != nil || len(update) == 0 {
		t.Fatalf("type the marker %s: %v", marker, changeErr)
	}
	return b.write(t, roomMessageSync, ygsync.EncodeUpdate(update))
}

func (b *roomProofBrowser) acknowledge(t *testing.T, marker string, status int) {
	t.Helper()
	b.await(t, "the stored acknowledgement of "+marker, func() bool {
		states, err := pairStatuses(b.trace, b.readErr != nil)
		if err != nil {
			t.Fatal(err)
		}
		if status >= len(states) || states[status] == editPending {
			return false
		}
		if states[status] != editAcknowledged {
			t.Fatalf("the browser's marker %s is %s, want acknowledged after storage", marker, states[status])
		}
		return true
	})
}

func (b *roomProofBrowser) contains(t *testing.T, marker string) {
	t.Helper()
	b.await(t, "the browser to receive "+marker+" without reconnecting", func() bool {
		return strings.Contains(renderDocument(b.doc), marker)
	})
}

func (b *roomProofBrowser) setAwareness(t *testing.T, client, clock uint64, state any) {
	t.Helper()
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode browser awareness: %v", err)
	}
	update := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(1)
		e.WriteVarUint(client)
		e.WriteVarUint(clock)
		e.WriteVarString(string(encoded))
	})
	b.write(t, roomMessageAwareness, encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarBytes(update) }))
}

func (b *roomProofBrowser) awarenessOnce(t *testing.T, client uint64, want any) {
	t.Helper()
	b.await(t, "the other browser's cursor and presence", func() bool {
		count := 0
		for _, state := range b.awareness[client] {
			var got any
			if json.Unmarshal(state, &got) == nil && reflect.DeepEqual(got, want) {
				count++
			}
		}
		if count > 1 {
			t.Fatalf("the other browser's cursor and presence arrived %d times, want once", count)
		}
		return count == 1
	})
}

func roomProofHTTPAppend(t *testing.T, process *dispatchProcess, artifactID, marker string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": marker + "\n"}}})
	if err != nil {
		t.Fatalf("encode the HTTP edit: %v", err)
	}
	process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", string(body), http.StatusOK)
}

type processRoomFaults struct {
	DropSent     []string `json:"drop_sent,omitempty"`
	DropReceived []string `json:"drop_received,omitempty"`
	Hold         []string `json:"hold,omitempty"`
	DropLegacy   []string `json:"drop_legacy,omitempty"`
	RereadOff    bool     `json:"reread_off,omitempty"`
	OwnerClosed  bool     `json:"owner_closed,omitempty"`
	Held         int      `json:"held,omitempty"`
}

var legacyRoomStateChannels = []string{
	"dispatch_doc_head", "dispatch_doc_changed", "dispatch_doc_removed", "dispatch_issue_open_changed",
	"dispatch_doc_query", "dispatch_doc_answer",
}

func setProcessRoomFaults(t *testing.T, process *dispatchProcess, faults processRoomFaults) {
	t.Helper()
	body, err := json.Marshal(faults)
	if err != nil {
		t.Fatalf("encode the room faults: %v", err)
	}
	process.call(t, http.MethodPut, "/api/v1/artifacts/_test/room-faults", string(body), http.StatusNoContent)
}

func readProcessRoomFaults(t *testing.T, process *dispatchProcess) processRoomFaults {
	t.Helper()
	body := process.call(t, http.MethodGet, "/api/v1/artifacts/_test/room-faults", "", http.StatusOK)
	var faults processRoomFaults
	if err := json.Unmarshal(body, &faults); err != nil {
		t.Fatalf("decode the room faults: %v: %s", err, body)
	}
	return faults
}

func processRoomState(t *testing.T, process *dispatchProcess, artifactID string) docs.YjsState {
	t.Helper()
	body := process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/yjs-state", "", http.StatusOK)
	var state docs.YjsState
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the room state: %v: %s", err, body)
	}
	return state
}

func processRoomCounters(t *testing.T, process *dispatchProcess, artifactID string) docs.RoomCounters {
	t.Helper()
	body := process.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/room-counters", "", http.StatusOK)
	var counters docs.RoomCounters
	if err := json.Unmarshal(body, &counters); err != nil {
		t.Fatalf("decode the room counters: %v: %s", err, body)
	}
	return counters
}

func decodedRoomState(t *testing.T, encoded *[]byte) *crdt.Doc {
	t.Helper()
	if encoded == nil {
		t.Fatal("the room or its stored history has no Yjs state")
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, *encoded, nil); err != nil {
		t.Fatalf("decode the room's Yjs state: %v", err)
	}
	return doc
}

func requireProcessRoomsEqual(t *testing.T, artifactID string, processes ...*dispatchProcess) {
	t.Helper()
	testwait.Until(t, "the resident rooms and stored history to end with equal state vectors", func() (string, bool) {
		var first *crdt.Doc
		for index, process := range processes {
			state := processRoomState(t, process, artifactID)
			if state.Live == nil || state.Stored == nil {
				return fmt.Sprintf("process %d: live=%t stored=%t", index, state.Live != nil, state.Stored != nil), false
			}
			live, stored := decodedRoomState(t, state.Live), decodedRoomState(t, state.Stored)
			if !reflect.DeepEqual(live.StateVector(), stored.StateVector()) || renderDocument(live) != renderDocument(stored) {
				return fmt.Sprintf("process %d: live=%v stored=%v", index, live.StateVector(), stored.StateVector()), false
			}
			if first != nil && !reflect.DeepEqual(first.StateVector(), live.StateVector()) {
				return fmt.Sprintf("process %d differs from the first room", index), false
			}
			first = live
		}
		return "all state vectors and rendered text agree", true
	})
}

func requireRoomEndedBy(t *testing.T, ended <-chan struct{}, committed time.Time, within time.Duration, what string) {
	t.Helper()
	left := time.Until(committed.Add(within))
	if left <= 0 {
		t.Fatalf("%s: the %s bound since the commit already passed", what, within)
	}
	timer := time.NewTimer(left)
	defer timer.Stop()
	select {
	case <-ended:
		t.Logf("%s: socket ended %s after commit", what, time.Since(committed))
	case <-timer.C:
		t.Fatalf("%s: the idle room's socket stayed open for %s after commit", what, within)
	case <-testwait.Context(t).Done():
		t.Fatalf("%s: the test ended before the socket closed", what)
	}
}

func rollbackRoomIssueChange(t *testing.T, pair *dispatchPair, key string) {
	t.Helper()
	tx, err := pair.database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatalf("begin a close that rolls back: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(testwait.Context(t), `update issues set status = 'done', closed_at = now() where key = $1`, key); err != nil {
		t.Fatalf("close the issue inside a transaction: %v", err)
	}
	if err := tx.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("roll the close back: %v", err)
	}
}
