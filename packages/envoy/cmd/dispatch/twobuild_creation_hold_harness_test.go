//go:build twobuild

// The harness of the creation hold's two-build rows (twobuild_creation_hold_test.go and
// twobuild_rollback_test.go): document-socket clients that present a page's schema numbers and
// keep every frame they send and read, the test hooks that hold one process's admission re-check
// and fail one read of the creation hold, the creation hold's read route, the rows a creation hold
// reads and writes, and the landing lines a process writes. A test client presents this release's
// schema version and the previous release's creatable version, as the head page does, and is
// admitted writable while either build serves; an older client presents both of the previous
// release's numbers. No row runs the previous release's page code.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deployHeartbeat is the registry pace of every process these rows start
// (DISPATCH_TEST_PROCESS_HEARTBEAT): the live window, and so the admission re-check's period, is
// three beats of it, so a row waits seconds, not a deployment's fifteen, for a killed process's row
// to leave the window and for a re-check to follow a change. Both builds beat at it, so neither
// reads the other's row as stale.
const deployHeartbeat = 2 * time.Second

// deployEnv is the environment of every process of the rolling-deploy rows: the shortened
// registry pace, and a settlement an hour after a change, so no settlement writes a row a step
// compares.
func deployEnv() map[string]string {
	return map[string]string{
		"DISPATCH_TEST_PROCESS_HEARTBEAT": deployHeartbeat.String(),
		"DISPATCH_TEST_SETTLE_DELAY":      "1h",
	}
}

// deploySeed is a document that holds no widened content: a requirement, whose base rule holds
// paragraphs alone, so a list or a heading inside it is widened content; a decision, whose base
// rule holds any block, so a list inside it is none; and a check.
const deploySeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n\n:::check{#check}\nChecked.\n:::\n"

// deployWidened is deploySeed with a heading inside the requirement, the document's first widened
// content; deployPlain is deploySeed with a heading at the top level and a list inside the
// decision, neither of which is widened content.
const (
	deployWidened = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n\n## Latency\n:::\n\n::::decision{#d1}\nWe chose Friday.\n::::\n\n:::check{#check}\nChecked.\n:::\n"
	deployPlain   = "## Latency\n\nEarlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n::::decision{#d1}\nWe chose Friday.\n\n- Listed in the decision.\n::::\n\n:::check{#check}\nChecked.\n:::\n"
)

// ───── the pages' numbers ───────────────────────────────────────────────────

// headPageNumbers is what the head page presents on its document socket: this release's schema
// version, and the previous release's creatable version, the highest since among the elements the
// previous release's manifest creates (packages/dispatch/web's presentedSchemaCreatable), so the
// previous release admits it writable while this release's processes serve beside it.
func headPageNumbers(previous blockManifest) schemaNumbers {
	return schemaNumbers{version: pmdoc.SchemaVersion(), creatable: previous.creatable()}
}

// olderPageNumbers is what a page of the previous release presents: both of that release's numbers.
func olderPageNumbers(previous blockManifest) schemaNumbers {
	return schemaNumbers{version: previous.Version, creatable: previous.creatable()}
}

// ───── a document-socket client ─────────────────────────────────────────────

// deployClient is one person's document-socket client on one document, as a page opens its
// socket: it presents page's numbers, sends its token and its SyncStep1 as each socket opens,
// applies every sync frame the room sends to doc, answers the room's SyncStep1 with a SyncStep2,
// and keeps one doc across its sockets, as the editor keeps its document across reconnects. It
// keeps every frame each socket sent and read, in order, so a row reads the admission's scope and
// its word on creation, the room's answer to each frame it sent, the refusal the room sent, and
// the close the room ended the socket with.
type deployClient struct {
	name       string
	login      string
	artifactID string
	page       schemaNumbers
	// owner is the test that made the client. Each socket closes when it ends, not when the step
	// that opened it ends, so a socket a step's reconnect opens serves the steps after it.
	owner *testing.T
	// mu guards doc's replacement, socket, and each socket's fields below its writes.
	mu     sync.Mutex
	doc    *crdt.Doc
	socket *deploySocket
}

// deploySocket is one socket of a deployClient and every frame it sent and read.
type deploySocket struct {
	conn *gws.Conn
	// writes holds one write at a time, and orders trace as the frames were written.
	writes sync.Mutex
	trace  []traceFrame
	// answered counts the frames of trace the room answers with a SyncStatus.
	answered int
	// ended is whether the reader has stopped; closeFrame is the code of the close frame the room
	// ended the socket with, 0 for none; failure is a frame the reader could not read or apply.
	ended      bool
	closeFrame int
	readErr    error
	failure    error
	changed    chan struct{}
	stopped    chan struct{}
}

// deployFrame is one frame a client sent that the room answers with a SyncStatus: the socket it
// went on and its place among that socket's answered frames.
type deployFrame struct {
	what   string
	socket *deploySocket
	index  int
}

// deployDial is one dial of the document's socket: the socket, or why the process refused it.
type deployDial struct {
	conn    *gws.Conn
	refusal string
}

func (d deployDial) String() string { return d.refusal }

// dialDeployClient connects login's client on the document id served by p, presenting page, with a
// new document of its own, and returns once the room has answered its token and sent it the
// document. It does not judge the scope: a row reads it (scope).
func dialDeployClient(t *testing.T, p *dispatchProcess, name, login, id string, page schemaNumbers) *deployClient {
	t.Helper()
	c := &deployClient{name: name, login: login, artifactID: id, page: page, owner: t, doc: crdt.New()}
	t.Cleanup(func() { c.document().Destroy() })
	c.connect(t, p)
	return c
}

// writableDeployClient is dialDeployClient for a client the room must admit read-write.
func writableDeployClient(t *testing.T, p *dispatchProcess, name, login, id string, page schemaNumbers) *deployClient {
	t.Helper()
	c := dialDeployClient(t, p, name, login, id, page)
	if scope := c.scope(); scope != "read-write" {
		t.Fatalf("%s was admitted %q, want read-write:\n%s", name, scope, p.Output.String())
	}
	return c
}

// tryDeployClient is dialDeployClient for a document a process may refuse to serve: one dial, and
// the client with "" where the room answered its token and sent the document, or why it did not.
func tryDeployClient(t *testing.T, p *dispatchProcess, name, login, id string, page schemaNumbers) (*deployClient, string) {
	t.Helper()
	c := &deployClient{name: name, login: login, artifactID: id, page: page, owner: t, doc: crdt.New()}
	t.Cleanup(func() { c.document().Destroy() })
	return c, c.tryConnect(t, p, false)
}

// root is the client's document's tree, read before the transaction that writes into it.
func (c *deployClient) root() *crdt.YXmlFragment {
	return c.document().GetXmlFragment(fragmentXML)
}

func (c *deployClient) document() *crdt.Doc {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doc
}

func (c *deployClient) current() *deploySocket {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.socket
}

// connect dials the document on p, sends the page's token, starts the socket's reader, sends its
// SyncStep1, and returns once the room has answered the token and sent the document, its SyncStep2
// read (tryConnect). It dials again after a refusal, as the provider does: a process refuses a dial
// between a closing room's hang-up and its removal.
func (c *deployClient) connect(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if refusal := c.tryConnect(t, p, true); refusal != "" {
		t.Fatalf("%s: %s:\n%s", c.name, refusal, p.Output.String())
	}
}

// tryConnect is connect that answers why the room did not take the socket, "" where it did: the
// refusal of the dial, once where redial is false, or the end of the socket before the room
// answered its token and sent the document. The token goes first, as the editor's provider sends
// it as each socket opens: a socket joins its room read-only, and the answer to its token is what
// makes it writable.
func (c *deployClient) tryConnect(t *testing.T, p *dispatchProcess, redial bool) string {
	t.Helper()
	url := fmt.Sprintf("ws://127.0.0.1:%d/ws/doc/%s?schema_version=%d&schema_creatable=%d", p.port, c.artifactID, c.page.version, c.page.creatable)
	header := asUser(c.login)
	dial := func() (deployDial, bool) {
		conn, response, err := gws.DefaultDialer.Dial(url, header)
		if err == nil {
			return deployDial{conn: conn}, true
		}
		refusal := err.Error()
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			refusal = fmt.Sprintf("%s %q: %v", response.Status, strings.TrimSpace(string(body)), err)
		}
		return deployDial{refusal: refusal}, false
	}
	var dialed deployDial
	if redial {
		dialed = testwait.Until(t, fmt.Sprintf("the room at %s to take %s's socket", url, c.name), dial)
	} else if dialed, _ = dial(); dialed.conn == nil {
		return "the process refused the dial: " + dialed.refusal
	}
	conn := dialed.conn
	socket := &deploySocket{conn: conn, changed: make(chan struct{}), stopped: make(chan struct{})}
	c.mu.Lock()
	c.socket = socket
	c.mu.Unlock()
	c.owner.Cleanup(func() {
		_ = conn.Close()
		<-socket.stopped
	})
	token := c.frame(roomMessageAuth, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(roomAuthToken)
		encoder.WriteVarString(strconv.Itoa(c.page.version))
	}))
	if _, err := c.write(socket, token); err != nil {
		t.Fatalf("send the token of %s's socket: %v", c.name, err)
	}
	go c.read(socket)
	if _, err := c.write(socket, c.frame(roomMessageSync, ygsync.EncodeSyncStep1(c.document()))); err != nil {
		t.Fatalf("send the SyncStep1 of %s's socket: %v", c.name, err)
	}
	synced, answered := false, false
	c.await(t, socket, fmt.Sprintf("the room to answer %s's token and send its socket the document", c.name), func() (string, bool) {
		for _, message := range socket.trace {
			switch {
			case message.sent:
			case message.frame.kind == roomMessageSync && message.frame.syncKind == ygsync.MsgSyncStep2:
				synced = true
			case message.frame.kind == roomMessageAuth:
				answered = true
			}
		}
		return fmt.Sprintf("%d frames sent and read", len(socket.trace)), (synced && answered) || socket.ended
	})
	if !synced || !answered {
		c.mu.Lock()
		code, readErr := socket.closeFrame, socket.readErr
		c.mu.Unlock()
		return fmt.Sprintf("the socket ended before the room answered its token and sent the document (answered %t, synced %t, close frame %d, read error %v)",
			answered, synced, code, readErr)
	}
	return ""
}

// handshake is the room's answer to the SyncStep2 the client sent the socket open now in answer to
// the room's SyncStep1: the first frame of the socket the room answers with a SyncStatus, which
// carries what the client's document holds that the room lacks.
func (c *deployClient) handshake(t *testing.T) editState {
	t.Helper()
	socket := c.current()
	c.await(t, socket, fmt.Sprintf("%s to answer the room's SyncStep1", c.name), func() (string, bool) {
		return fmt.Sprintf("%d answered frames sent", socket.answered), socket.answered > 0 || socket.ended
	})
	return c.answer(t, &deployFrame{what: "reconnect's SyncStep2", socket: socket, index: 0})
}

// frame is one Hocuspocus message of the client's document: the document's name, kind, and body.
func (c *deployClient) frame(kind uint64, body []byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(c.artifactID)
		encoder.WriteVarUint(kind)
		encoder.WriteRaw(body)
	})
}

// write sends message, one frame, on s, recorded in s's trace before it is written, and answers
// its place among the frames s sent that the room answers with a SyncStatus, -1 for another frame.
func (c *deployClient) write(s *deploySocket, message []byte) (int, error) {
	frame, err := readRoomFrame(message)
	if err != nil {
		return 0, fmt.Errorf("read the frame the client sends: %w", err)
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	c.mu.Lock()
	s.trace = append(s.trace, traceFrame{sent: true, frame: frame})
	index := -1
	if frame.answeredWithStatus() {
		index = s.answered
		s.answered++
	}
	s.changedLocked()
	c.mu.Unlock()
	return index, s.conn.WriteMessage(gws.BinaryMessage, message)
}

// read reads s until it ends: it applies each sync frame to the client's document, records each
// frame, and answers the room's SyncStep1 with the SyncStep2 of what the document holds that the
// room lacks. The code of the room's close frame is kept from the read that ended the socket.
func (c *deployClient) read(s *deploySocket) {
	defer close(s.stopped)
	for {
		_, message, err := s.conn.ReadMessage()
		if err != nil {
			c.end(s, err, nil)
			return
		}
		frame, err := readRoomFrame(message)
		if err != nil {
			c.end(s, nil, fmt.Errorf("read a frame the room sent: %w", err))
			return
		}
		var reply []byte
		if frame.kind == roomMessageSync {
			decoder := encoding.NewDecoder(message)
			_, _ = decoder.ReadVarString()
			_, _ = decoder.ReadVarUint()
			if reply, err = ygsync.ApplySyncMessage(c.document(), decoder.RemainingBytes(), nil); err != nil {
				c.end(s, nil, fmt.Errorf("apply a sync frame the room sent: %w", err))
				return
			}
		}
		c.mu.Lock()
		s.trace = append(s.trace, traceFrame{frame: frame})
		s.changedLocked()
		c.mu.Unlock()
		if frame.kind == roomMessageSync && frame.syncKind == ygsync.MsgSyncStep1 && reply != nil {
			// A write that fails finds the socket ended, which the next read reports.
			_, _ = c.write(s, c.frame(roomMessageSync, reply))
		}
	}
}

func (c *deployClient) end(s *deploySocket, readErr, failure error) {
	if failure != nil {
		_ = s.conn.Close()
	}
	var closed *gws.CloseError
	c.mu.Lock()
	defer c.mu.Unlock()
	if errors.As(readErr, &closed) {
		s.closeFrame = closed.Code
	}
	s.ended, s.readErr, s.failure = true, readErr, failure
	s.changedLocked()
}

func (s *deploySocket) changedLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// await waits through the shared wait until holds, read under the client's lock at each change of
// s, reports true. A reader that stopped on a frame it could not read or apply fails the test.
func (c *deployClient) await(t *testing.T, s *deploySocket, what string, holds func() (string, bool)) {
	t.Helper()
	var failure error
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if s.failure != nil {
			failure = s.failure
			return failure.Error(), true, s.changed
		}
		reading, held := holds()
		return reading, held, s.changed
	})
	if failure != nil {
		t.Fatalf("%s's socket: %v", c.name, failure)
	}
}

// scope is the scope the room's answer to the token of the socket open now granted, "read-write"
// or "readonly", or "" where it granted none.
func (c *deployClient) scope() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, message := range c.socket.trace {
		if !message.sent && message.frame.kind == roomMessageAuth {
			return message.frame.scope
		}
	}
	return ""
}

// word is the admission's word on creation of the socket open now: the creation hold's tagged form
// carried by the Stateless frame right after the room's answer to the token, as the head page takes
// it, and false where that frame is no such word (the previous release's admission sends none).
func (c *deployClient) word(t *testing.T) (creationhold.Shown, bool) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	trace := c.socket.trace
	for index, message := range trace {
		if message.sent || message.frame.kind != roomMessageAuth {
			continue
		}
		for _, next := range trace[index+1:] {
			if next.sent {
				continue
			}
			payload, held := strings.CutPrefix(next.frame.stateless, contracts.DocumentCreationMessagePrefix)
			if next.frame.kind != roomMessageStateless || !held {
				return creationhold.Shown{}, false
			}
			return decodeShown(t, payload), true
		}
		return creationhold.Shown{}, false
	}
	return creationhold.Shown{}, false
}

// requireWord fails the test unless the socket open now was admitted with the word want.
func (c *deployClient) requireWord(t *testing.T, want creationhold.Shown, when string) {
	t.Helper()
	got, held := c.word(t)
	if !held {
		t.Fatalf("%s %s: the frame after the room's answer to its token is no word on creation, want %s", c.name, when, shownText(want))
	}
	if shownText(got) != shownText(want) {
		t.Fatalf("%s %s: admitted with the word %s, want %s", c.name, when, shownText(got), shownText(want))
	}
}

// edit makes change in the client's document, as an editor's keystroke does, and answers the
// update it made, unsent. change reads nothing of the document: each element it writes into is
// read before (element), since the transaction holds the document's lock.
func (c *deployClient) edit(t *testing.T, what string, change func(*crdt.Transaction)) []byte {
	t.Helper()
	update := docspeer.Transact(c.document(), change)
	if len(update) == 0 {
		t.Fatalf("%s: %s made no update", c.name, what)
	}
	return update
}

// send writes update on the socket open now as a sync Update frame, as the editor sends a
// keystroke or a frame of its pending edits, and answers the frame.
func (c *deployClient) send(t *testing.T, what string, update []byte) *deployFrame {
	t.Helper()
	socket := c.current()
	index, err := c.write(socket, c.frame(roomMessageSync, ygsync.EncodeUpdate(update)))
	if err != nil {
		t.Fatalf("%s: send %s: %v", c.name, what, err)
	}
	return &deployFrame{what: what, socket: socket, index: index}
}

// answer waits until the room has answered f with a SyncStatus, or f's socket has ended, and
// answers f's state then.
func (c *deployClient) answer(t *testing.T, f *deployFrame) editState {
	t.Helper()
	var state editState
	var err error
	c.await(t, f.socket, fmt.Sprintf("the room's answer to %s's %s", c.name, f.what), func() (string, bool) {
		var states []editState
		if states, err = pairStatuses(f.socket.trace, f.socket.ended); err != nil {
			return err.Error(), true
		}
		state = states[f.index]
		return string(state), state != editPending
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// requireAcknowledged fails the test unless the room stored f: a SyncStatus of 1.
func (c *deployClient) requireAcknowledged(t *testing.T, f *deployFrame) {
	t.Helper()
	if state := c.answer(t, f); state != editAcknowledged {
		t.Fatalf("the room answered %s's %s %s, want acknowledged (socket ended %t, close frame %d)", c.name, f.what, state, c.ended(), c.closeFrame())
	}
}

// awaitEnd waits until the socket open now has ended, and answers the code of the room's close
// frame, 0 for none.
func (c *deployClient) awaitEnd(t *testing.T) int {
	t.Helper()
	socket := c.current()
	c.await(t, socket, fmt.Sprintf("%s's socket to end", c.name), func() (string, bool) {
		return fmt.Sprintf("%d frames sent and read", len(socket.trace)), socket.ended
	})
	return c.closeFrame()
}

// awaitEndWithin is awaitEnd bounded by within, for a close a row requires within a window: it
// answers false where the socket is still open then.
func (c *deployClient) awaitEndWithin(within time.Duration) (bool, int) {
	socket := c.current()
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		ended, code, changed := socket.ended, socket.closeFrame, socket.changed
		c.mu.Unlock()
		if ended {
			return true, code
		}
		select {
		case <-changed:
		case <-deadline.C:
			return false, 0
		}
	}
}

func (c *deployClient) ended() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.socket.ended
}

func (c *deployClient) closeFrame() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.socket.closeFrame
}

// refusal is the payload of the refusal message the room sent on the socket open now
// (contracts.DocumentUpdateRefusedMessagePrefix), and false where it sent none.
func (c *deployClient) refusal(t *testing.T) (deployRefusal, bool) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, message := range c.socket.trace {
		payload, refused := strings.CutPrefix(message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix)
		if message.sent || message.frame.kind != roomMessageStateless || !refused {
			continue
		}
		return decodeRefusal(t, payload), true
	}
	return deployRefusal{}, false
}

// requireHoldRefusal fails the test unless the room refused f with the creation hold's refusal: no
// SyncStatus of 1 for f, the refusal message naming the hold want, and the close frame 4413.
func (c *deployClient) requireHoldRefusal(t *testing.T, f *deployFrame, want creationhold.Shown) {
	t.Helper()
	if state := c.answer(t, f); state == editAcknowledged {
		t.Fatalf("the room stored %s's %s, want the creation hold's refusal %s", c.name, f.what, shownText(want))
	}
	code := c.awaitEnd(t)
	refusal, refused := c.refusal(t)
	switch {
	case code != contracts.DocumentTooLargeCloseCode:
		t.Fatalf("the room ended %s's socket after its %s with close frame %d, want %d, the refusal; refusal message %t", c.name, f.what, code, contracts.DocumentTooLargeCloseCode, refused)
	case !refused || refusal.held == nil:
		t.Fatalf("the room's refusal of %s's %s names no creation hold (refusal message %t, payload %s)", c.name, f.what, refused, refusal.raw)
	case shownText(*refusal.held) != shownText(want):
		t.Fatalf("the room's refusal of %s's %s names the hold %s, want %s", c.name, f.what, shownText(*refusal.held), shownText(want))
	}
}

// requireRefused fails the test unless the room refused f, for any cause: no SyncStatus of 1 for f,
// and the close frame 4413.
func (c *deployClient) requireRefused(t *testing.T, f *deployFrame) {
	t.Helper()
	if state := c.answer(t, f); state == editAcknowledged {
		t.Fatalf("the room stored %s's %s, want it refused", c.name, f.what)
	}
	if code := c.awaitEnd(t); code != contracts.DocumentTooLargeCloseCode {
		t.Fatalf("the room ended %s's socket after its %s with close frame %d, want %d, the refusal", c.name, f.what, code, contracts.DocumentTooLargeCloseCode)
	}
}

// requireBusyClose fails the test unless the room answered f with the transient busy close: no
// SyncStatus of 1 for f, no refusal message, so the page keeps nothing of it and sends it again,
// and the close frame 4503.
func (c *deployClient) requireBusyClose(t *testing.T, f *deployFrame) {
	t.Helper()
	if state := c.answer(t, f); state == editAcknowledged {
		t.Fatalf("the room stored %s's %s, want the busy close", c.name, f.what)
	}
	code := c.awaitEnd(t)
	if refusal, refused := c.refusal(t); refused {
		t.Fatalf("the room sent %s a refusal of its %s (%s), so the page would keep the edit rather than send it again", c.name, f.what, refusal.raw)
	}
	if code != contracts.DocumentBusyCloseCode {
		t.Fatalf("the room ended %s's socket after its %s with close frame %d, want %d, the busy close", c.name, f.what, code, contracts.DocumentBusyCloseCode)
	}
}

// reconnect closes the socket open now, if still open, and connects again with the document the
// client kept, as the editor does once its socket closed: the SyncStep2 it answers the room's
// SyncStep1 with carries what the room lacks.
func (c *deployClient) reconnect(t *testing.T, p *dispatchProcess) {
	t.Helper()
	last := c.current()
	_ = last.conn.Close()
	testwait.Receive(t, "the reader of "+c.name+"'s last socket to stop", last.stopped)
	c.connect(t, p)
}

// reconnectKeeping is reconnect for a page that keeps a refused edit apart from what it sends: its
// document is the room's again, so the reconnect's SyncStep2 carries nothing the room refused.
func (c *deployClient) reconnectKeeping(t *testing.T, p *dispatchProcess) {
	t.Helper()
	last := c.current()
	_ = last.conn.Close()
	testwait.Receive(t, "the reader of "+c.name+"'s last socket to stop", last.stopped)
	fresh := crdt.New()
	c.mu.Lock()
	previous := c.doc
	c.doc = fresh
	c.mu.Unlock()
	previous.Destroy()
	c.connect(t, p)
}

// holds is whether the client's document holds words.
func (c *deployClient) holds(words string) bool {
	return strings.Contains(c.document().GetXmlFragment(fragmentXML).ToXML(), words)
}

// awaitHolds waits until the room has relayed words to the client.
func (c *deployClient) awaitHolds(t *testing.T, words string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to receive %q", c.name, words), func() (string, bool) {
		return c.document().GetXmlFragment(fragmentXML).ToXML(), c.holds(words)
	})
}

// fragmentXML is the XML fragment a Proof document's tree is in.
const fragmentXML = "prosemirror"

// element is the element of the client's document whose block id is id, read before the
// transaction that writes into it.
func (c *deployClient) element(t *testing.T, id string) *crdt.YXmlElement {
	t.Helper()
	return elementWithID(t, c.document(), id)
}

// topLevelIndex is the place of the top-level block whose id is id in the client's document.
func (c *deployClient) topLevelIndex(t *testing.T, id string) int {
	t.Helper()
	for index, child := range c.document().GetXmlFragment(fragmentXML).Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		if value, held := element.GetAttribute(pmdoc.BlockIDAttr); held && value == id {
			return index
		}
	}
	t.Fatalf("%s's document holds no top-level block %s", c.name, id)
	return 0
}

// ───── the content a frame writes ───────────────────────────────────────────

// insertParagraph puts a paragraph of words into holder at at.
func insertParagraph(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, words string) {
	paragraph := crdt.NewYXmlElement("paragraph")
	holder.InsertElement(txn, at, paragraph)
	text := crdt.NewYXmlText()
	paragraph.InsertText(txn, 0, text)
	text.Insert(txn, 0, words, nil)
}

// insertList puts into holder at at a bullet list of one item of a paragraph for each of items,
// and answers the list.
func insertList(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, items ...string) *crdt.YXmlElement {
	list := crdt.NewYXmlElement("bullet_list")
	holder.InsertElement(txn, at, list)
	for index, words := range items {
		insertListItem(txn, list, index, words)
	}
	return list
}

// insertListItem puts an item holding a paragraph of words into list at at.
func insertListItem(txn *crdt.Transaction, list *crdt.YXmlElement, at int, words string) {
	item := crdt.NewYXmlElement("list_item")
	list.InsertElement(txn, at, item)
	insertParagraph(txn, &item.YXmlFragment, 0, words)
}

// insertHeading puts a heading of level 2 holding words into holder at at.
func insertHeading(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, words string) {
	heading := crdt.NewYXmlElement("heading")
	holder.InsertElement(txn, at, heading)
	heading.SetAttributeValue(txn, "level", float64(2))
	text := crdt.NewYXmlText()
	heading.InsertText(txn, 0, text)
	text.Insert(txn, 0, words, nil)
}

// insertCodeBlock puts a code block holding words into holder at at.
func insertCodeBlock(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, words string) {
	code := crdt.NewYXmlElement("code_block")
	holder.InsertElement(txn, at, code)
	text := crdt.NewYXmlText()
	code.InsertText(txn, 0, text)
	text.Insert(txn, 0, words, nil)
}

// insertRequirement puts at at a requirement whose block id is id holding a paragraph of words, and
// answers it.
func insertRequirement(txn *crdt.Transaction, holder *crdt.YXmlFragment, at int, id, words string) *crdt.YXmlElement {
	requirement := crdt.NewYXmlElement("requirement")
	holder.InsertElement(txn, at, requirement)
	requirement.SetAttributeValue(txn, pmdoc.BlockIDAttr, id)
	insertParagraph(txn, &requirement.YXmlFragment, 0, words)
	return requirement
}

// ───── the creation hold as callers are shown it ────────────────────────────

// decodeShown reads payload as the creation hold's tagged form (creationhold.Shown).
func decodeShown(t *testing.T, payload string) creationhold.Shown {
	t.Helper()
	var shown creationhold.Shown
	if err := json.Unmarshal([]byte(payload), &shown); err != nil {
		t.Fatalf("decode the creation hold's tagged form %s: %v", payload, err)
	}
	return shown
}

// shownText is shown as Dispatch writes it, which two forms compare by.
func shownText(shown creationhold.Shown) string {
	text, _ := json.Marshal(shown)
	return string(text)
}

// The forms of the creation hold the rows compare with: allowed, unread, and held by the roll.
var (
	shownAllowed = creationhold.Shown{State: creationhold.StateAllowed}
	shownUnread  = creationhold.Unread()
	shownRoll    = creationhold.Shown{State: creationhold.StateHeld, Roll: true}
)

// shownDaemons is the hold held by the named daemons alone, each with its cause and, for below, its
// declared number, as a caller that sees every one of them is shown it.
func shownDaemons(daemons ...creationhold.ShownDaemon) creationhold.Shown {
	return creationhold.Shown{State: creationhold.StateHeld, Daemons: daemons}
}

// deployRefusal is a refusal message's payload: the refused items, and the creation hold where the
// hold refused them.
type deployRefusal struct {
	raw  string
	held *creationhold.Shown
}

// decodeRefusal reads payload: an object {"items", "held"} for a refusal by the creation hold, and
// the array of the refused items for every other refusal.
func decodeRefusal(t *testing.T, payload string) deployRefusal {
	t.Helper()
	refusal := deployRefusal{raw: payload}
	if !strings.HasPrefix(strings.TrimSpace(payload), "{") {
		return refusal
	}
	var object struct {
		Items [][2]uint64         `json:"items"`
		Held  *creationhold.Shown `json:"held"`
	}
	if err := json.Unmarshal([]byte(payload), &object); err != nil {
		t.Fatalf("decode the refusal message's payload %s: %v", payload, err)
	}
	refusal.held = object.Held
	return refusal
}

// creationRead is GET /api/v2/block-schema/creation on p, as login: one read of the creation hold,
// as that caller is shown it.
func creationRead(t *testing.T, p *dispatchProcess, login string) creationhold.Shown {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v2/block-schema/creation", "", asUser(login))
	if answer.status != http.StatusOK {
		t.Fatalf("GET /api/v2/block-schema/creation as %s: %s", login, answer)
	}
	return decodeShown(t, string(answer.body))
}

// creationReadPace is how often awaitCreationRead reads the route: each read is a request that
// reads the live processes and the daemons' declarations, which the wait's own pace would ask a
// hundred times a second.
const creationReadPace = 200 * time.Millisecond

// awaitCreationRead waits, within bound, until p's read route shows login want, and fails the
// test naming what it showed at the bound. A bound, not the test's own give-up, since a row whose
// creation state never changes is the failure a control looks for.
func awaitCreationRead(t *testing.T, p *dispatchProcess, login string, want creationhold.Shown, bound time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(bound)
	var got creationhold.Shown
	var read time.Time
	testwait.Until(t, what+": the read route shows "+login+" "+shownText(want), func() (creationhold.Shown, bool) {
		if time.Since(read) >= creationReadPace {
			got, read = creationRead(t, p, login), time.Now()
		}
		return got, shownText(got) == shownText(want) || read.After(deadline)
	})
	if shownText(got) != shownText(want) {
		t.Fatalf("%s: the read route shows %s %s after %s, want %s", what, login, shownText(got), bound, shownText(want))
	}
}

// requireCreationHeld fails the test unless answer is the retryable conflict of a write the
// creation hold refused, 409 CREATION_HELD, whose held is want.
func requireCreationHeld(t *testing.T, answer httpAnswer, want creationhold.Shown, what string) {
	t.Helper()
	var body struct {
		Code string             `json:"code"`
		Held creationhold.Shown `json:"held"`
	}
	if answer.status != http.StatusConflict || json.Unmarshal(answer.body, &body) != nil || body.Code != "CREATION_HELD" {
		t.Fatalf("%s: %s, want 409 CREATION_HELD", what, answer)
	}
	if shownText(body.Held) != shownText(want) {
		t.Fatalf("%s: the conflict's held is %s, want %s", what, shownText(body.Held), shownText(want))
	}
}

// creationHeldShown is the held of answer, a 409 CREATION_HELD, and false for any other answer.
func creationHeldShown(answer httpAnswer) (creationhold.Shown, bool) {
	var body struct {
		Code string             `json:"code"`
		Held creationhold.Shown `json:"held"`
	}
	if answer.status != http.StatusConflict || json.Unmarshal(answer.body, &body) != nil || body.Code != "CREATION_HELD" {
		return creationhold.Shown{}, false
	}
	return body.Held, true
}

// ───── the test hooks ───────────────────────────────────────────────────────

// recheckCounts is p's admission re-check's counts (GET /api/v1/artifacts/_test/schema-rechecks).
func recheckCounts(t *testing.T, p *dispatchProcess) docs.SchemaRecheckCounts {
	t.Helper()
	var counts docs.SchemaRecheckCounts
	getJSON(t, p, "/api/v1/artifacts/_test/schema-rechecks", &counts)
	return counts
}

// holdRecheck holds p's admission re-check (POST /api/v1/_test/schema-recheck/hold) and returns
// once a tick has gone by held: the re-check runs its ticks one after another, so no pass that
// began before the hold is still running then, and none runs until releaseRecheck.
func holdRecheck(t *testing.T, p *dispatchProcess) {
	t.Helper()
	var held docs.SchemaRecheckCounts
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/_test/schema-recheck/hold", "", http.StatusOK), &held); err != nil {
		t.Fatalf("decode the held re-check's counts: %v", err)
	}
	testwait.Until(t, "a tick of the held re-check to go by", func() (docs.SchemaRecheckCounts, bool) {
		counts := recheckCounts(t, p)
		return counts, counts.Skipped > held.Skipped
	})
}

// releaseRecheck lets p's re-check run its passes again (POST /api/v1/_test/schema-recheck/release).
func releaseRecheck(t *testing.T, p *dispatchProcess) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/_test/schema-recheck/release", "", http.StatusOK)
}

// awaitRecheck waits until a pass of p's re-check that began after now has run: two passes past
// the count read now, since one pass may have begun before it. A held re-check runs none, so the
// wait gives up at the test's own give-up.
func awaitRecheck(t *testing.T, p *dispatchProcess) {
	t.Helper()
	from := recheckCounts(t, p).Passes
	testwait.Until(t, "a re-check pass that began after the change", func() (docs.SchemaRecheckCounts, bool) {
		counts := recheckCounts(t, p)
		return counts, counts.Passes >= from+2
	})
}

// recheckWindow is p's re-check's period, the live window of its registry.
func recheckWindow(t *testing.T, p *dispatchProcess) time.Duration {
	t.Helper()
	return time.Duration(recheckCounts(t, p).LiveWindowMs) * time.Millisecond
}

// recheckFailureLine is the line p's re-check writes when a pass cannot read the live fleet or
// the creation hold (docs' RunSchemaAdmission).
const recheckFailureLine = "dispatch: re-check the document sockets' schema admission"

// armedHoldRead runs prepare, then arms p's next read of the creation hold to fail at read
// (POST /api/v1/_test/creation-hold/fail), runs write on what prepare made, and answers what write
// answered. prepare makes what reads the hold before the write, a socket's admission among them,
// so none of it takes the failure. The armed failure is taken by whichever read comes next, and p's
// re-check reads the hold each window: where took says write's own read did not fail and p logged a
// failed re-check pass meanwhile, the re-check took the failure, and both run again.
func armedHoldRead[P, T any](t *testing.T, p *dispatchProcess, read string, prepare func() P, write func(P) T, took func(T) bool) T {
	t.Helper()
	for attempt := 1; ; attempt++ {
		prepared := prepare()
		before := len(p.logLines(recheckFailureLine))
		p.call(t, http.MethodPost, "/api/v1/_test/creation-hold/fail", jsonBody(t, map[string]string{"read": read}), http.StatusNoContent)
		answer := write(prepared)
		if took(answer) || len(p.logLines(recheckFailureLine)) == before || attempt == 5 {
			return answer
		}
		t.Logf("attempt %d: the re-check took the %s read's armed failure; the write runs again", attempt, read)
	}
}

// ───── the rows the creation hold reads and writes ──────────────────────────

// nameDaemon names project's Legion daemon in legion_settings, as an operator names one, through
// p's route (PUT /api/v2/projects/{key}/legion/daemon).
func nameDaemon(t *testing.T, p *dispatchProcess, project string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v2/projects/"+project+"/legion/daemon",
		jsonBody(t, map[string]string{"state_url": "https://legion-" + strings.ToLower(project) + ".example"}), asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("name %s's Legion daemon through the %s: %s", project, p.Cmd.Path, answer)
	}
}

// unnameDaemon removes project's row of legion_settings through p's route
// (DELETE /api/v2/projects/{key}/legion/daemon).
func unnameDaemon(t *testing.T, p *dispatchProcess, project string) {
	t.Helper()
	answer := p.send(t, http.MethodDelete, "/api/v2/projects/"+project+"/legion/daemon", "", asUser(dispatchTestLogin))
	if answer.status != http.StatusNoContent {
		t.Fatalf("remove %s's Legion daemon through the %s: %s", project, p.Cmd.Path, answer)
	}
}

// seedDeclaration writes project's daemon's declaration of contract, renewed renewedAhead from
// now on the database's clock: a record a row reads as it stands, with no request of the daemon's.
func seedDeclaration(t *testing.T, database *store.Store, project string, contract int, renewedAhead time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into legion_daemon_declarations (project, contract, declared_at, renewed_at)
		values ($1, $2, now(), now() + $3::double precision * interval '1 second')
		on conflict (project) do update set contract = excluded.contract, declared_at = excluded.declared_at, renewed_at = excluded.renewed_at`,
		project, contract, renewedAhead.Seconds()); err != nil {
		t.Fatalf("seed %s's declaration of %d: %v", project, contract, err)
	}
}

// readFloor is the document's read floor, and false where the store holds none.
func readFloor(t *testing.T, database *store.Store, artifactID string) (int, bool) {
	t.Helper()
	var floor int
	err := database.Pool.QueryRow(context.Background(), `select read_version from document_read_floors where artifact_id = $1`, artifactID).Scan(&floor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the read floor of %s: %v", artifactID, err)
	}
	return floor, true
}

// requireNoFloor fails the test where the store holds a read floor for the document.
func requireNoFloor(t *testing.T, database *store.Store, artifactID, when string) {
	t.Helper()
	if floor, held := readFloor(t, database, artifactID); held {
		t.Fatalf("%s: the store holds the read floor %d for %s, want none", when, floor, artifactID)
	}
}

// requireFloor fails the test unless the store holds this release's read floor for the document.
func requireFloor(t *testing.T, database *store.Store, artifactID, when string) {
	t.Helper()
	if floor, held := readFloor(t, database, artifactID); !held || floor != pmdoc.SchemaVersion() {
		t.Fatalf("%s: the store holds the read floor %d (held %t) for %s, want %d", when, floor, held, artifactID, pmdoc.SchemaVersion())
	}
}

// guardedMarkers counts the document's guarded-part markers, and those of them a read of the
// creation hold judged (read_at set).
func guardedMarkers(t *testing.T, database *store.Store, artifactID string) (markers, read int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*), count(read_at) from doc_guarded_ranges where artifact_id = $1`, artifactID).Scan(&markers, &read); err != nil {
		t.Fatalf("read the guarded-part markers of %s: %v", artifactID, err)
	}
	return markers, read
}

// refusedClients counts the document's rows of refused clients.
func refusedClients(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var refused int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from doc_refused_clients where artifact_id = $1`, artifactID).Scan(&refused); err != nil {
		t.Fatalf("read the refused clients of %s: %v", artifactID, err)
	}
	return refused
}

// storedWords is whether the document's real stored load holds words.
func storedWords(t *testing.T, database *store.Store, artifactID, words string) bool {
	t.Helper()
	return strings.Contains(checkedPageStored(t, database, artifactID).GetXmlFragment(fragmentXML).ToXML(), words)
}

// requireNotStored fails the test where the document's real stored load holds words.
func requireNotStored(t *testing.T, database *store.Store, artifactID, words, when string) {
	t.Helper()
	if storedWords(t, database, artifactID, words) {
		t.Fatalf("%s: the store holds %q in %s", when, words, artifactID)
	}
}

// awaitStored waits until the document's real stored load holds words.
func awaitStored(t *testing.T, database *store.Store, artifactID, words string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the store to hold %q in %s", words, artifactID), func() (bool, bool) {
		held := storedWords(t, database, artifactID, words)
		return held, held
	})
}

// registryRows counts the server_processes rows of build commit, live or not: a row stays until its
// process deregisters or a prune deletes it.
func registryRows(t *testing.T, database *store.Store, commit string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from server_processes where commit = $1`, commit).Scan(&rows); err != nil {
		t.Fatalf("read the registry rows of commit %s: %v", commit, err)
	}
	return rows
}

// ───── the landing lines ────────────────────────────────────────────────────

// landingLine is one dispatch-first-widened-content/v1 line a process wrote: the line as written,
// its writer, its time, and the rows and declared numbers of the read that judged the landing.
type landingLine struct {
	raw      string
	writer   string
	at       time.Time
	rows     []landingDaemon
	declared []landingDaemon
}

func (l landingLine) String() string { return strings.TrimSpace(l.raw) }

// landingDaemon is one daemon of a landing line's rows or declared numbers: its project, its number
// or "none", and for a row whether it lapsed.
type landingDaemon struct {
	project, contract string
	lapsed            bool
}

// landingLines is every landing line p wrote, in order: each a JSON object on its own line of the
// process's stderr, which carries its schema.
func landingLines(t *testing.T, p *dispatchProcess) []landingLine {
	t.Helper()
	type written struct {
		Project  string `json:"project"`
		Contract any    `json:"contract"`
		Lapsed   bool   `json:"lapsed"`
	}
	var lines []landingLine
	for _, raw := range p.logLines(`"schema":"` + creationhold.LandingSchema + `"`) {
		var line struct {
			Schema   string    `json:"schema"`
			Writer   string    `json:"writer"`
			At       time.Time `json:"at"`
			Rows     []written `json:"rows"`
			Declared []written `json:"declared"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil || line.Schema != creationhold.LandingSchema {
			t.Fatalf("read the landing line %q: %v", raw, err)
		}
		daemons := func(from []written) []landingDaemon {
			var daemons []landingDaemon
			for _, daemon := range from {
				daemons = append(daemons, landingDaemon{project: daemon.Project, contract: fmt.Sprint(daemon.Contract), lapsed: daemon.Lapsed})
			}
			return daemons
		}
		lines = append(lines, landingLine{raw: raw, writer: line.Writer, at: line.At, rows: daemons(line.Rows), declared: daemons(line.Declared)})
	}
	return lines
}

// daemonsText is daemons as a failure names them.
func daemonsText(daemons []landingDaemon) string {
	parts := make([]string, 0, len(daemons))
	for _, daemon := range daemons {
		parts = append(parts, fmt.Sprintf("%s@%s(lapsed %t)", daemon.project, daemon.contract, daemon.lapsed))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// landingLineBound is how long awaitLandingLines waits, once a row has seen stored the content a
// landing line is for: the process writes the line as it stores that content. A bound, not the
// test's own give-up, since a landing that writes no line is the failure a control looks for, and a
// wait to the give-up would leave the steps after it no time of the binary's to run in.
const landingLineBound = 20 * time.Second

// awaitLandingLines waits, within landingLineBound, until p has written more than before landing
// lines, and answers the new ones; it fails the test where p wrote none.
func awaitLandingLines(t *testing.T, p *dispatchProcess, before int) []landingLine {
	t.Helper()
	deadline := time.Now().Add(landingLineBound)
	lines := testwait.Until(t, "a landing line", func() ([]landingLine, bool) {
		lines := landingLines(t, p)
		return lines[min(before, len(lines)):], len(lines) > before || time.Now().After(deadline)
	})
	if len(lines) == 0 {
		t.Fatalf("the process wrote no landing line within %s of the content being stored", landingLineBound)
	}
	return lines
}
