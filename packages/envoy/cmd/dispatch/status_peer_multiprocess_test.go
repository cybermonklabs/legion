//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type statusPeer struct {
	login      string
	artifactID string
	doc        *crdt.Doc
	mu         sync.Mutex
	socket     *statusSocket
	edits      []*keptEdit
	barriers   uint64
}

const statusPeerAwarenessClient uint64 = 4004

type keptEdit struct {
	marker  string
	update  []byte
	carried []carriedFrame
	resent  bool
}

type carriedFrame struct {
	socket *statusSocket
	index  int
}

type statusSocket struct {
	conn     *gws.Conn
	writes   sync.Mutex
	trace    []traceFrame
	answered int
	ended    bool
	readErr  error
	failure  error
	changed  chan struct{}
	stopped  chan struct{}
}

func openStatusPeer(t *testing.T, process *dispatchProcess, login, artifactID string) *statusPeer {
	t.Helper()
	peer := &statusPeer{login: login, artifactID: artifactID, doc: crdt.New()}
	peer.connect(t, process)
	if state := peer.awaitHandshake(t); state != editAcknowledged {
		t.Fatalf("the room answered the handshake of %s's socket %s, want acknowledged:\n%s", login, state, process.Output.String())
	}
	return peer
}

type dialAttempt struct {
	conn    *gws.Conn
	refusal string
}

func (a dialAttempt) String() string { return a.refusal }

func (p *statusPeer) connect(t *testing.T, process *dispatchProcess) {
	t.Helper()
	url := process.documentURL(p.artifactID)
	header := asUser(p.login)
	conn := testwait.Until(t, fmt.Sprintf("the room at %s to take %s's socket", url, p.login), func() (dialAttempt, bool) {
		conn, response, err := gws.DefaultDialer.Dial(url, header)
		if err == nil {
			return dialAttempt{conn: conn}, true
		}
		refusal := err.Error()
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			refusal = fmt.Sprintf("%s %q: %v", response.Status, strings.TrimSpace(string(body)), err)
		}
		return dialAttempt{refusal: refusal}, false
	}).conn
	socket := &statusSocket{conn: conn, changed: make(chan struct{}), stopped: make(chan struct{})}
	p.mu.Lock()
	p.socket = socket
	p.mu.Unlock()
	t.Cleanup(func() {
		_ = conn.Close()
		<-socket.stopped
	})
	token := p.frame(roomMessageAuth, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(roomAuthToken)
		encoder.WriteVarString(strconv.Itoa(pmdoc.SchemaVersion()))
	}))
	if _, err := p.write(socket, token, nil); err != nil {
		t.Fatalf("send the token of %s's socket: %v", p.login, err)
	}
	go p.read(socket)
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeSyncStep1(p.doc)), nil); err != nil {
		t.Fatalf("send the SyncStep1 of %s's socket: %v", p.login, err)
	}
	synced, answered, scope := false, false, ""
	p.awaitSocket(t, socket, fmt.Sprintf("the room to answer %s's token and send its socket the document", p.login), func() (string, bool) {
		for _, message := range socket.trace {
			switch {
			case message.sent:
			case message.frame.kind == roomMessageSync && message.frame.syncKind == ygsync.MsgSyncStep2:
				synced = true
			case message.frame.kind == roomMessageAuth && !answered:
				answered, scope = true, message.frame.scope
			}
		}
		return fmt.Sprintf("%d frames sent and read", len(socket.trace)), (synced && answered) || socket.ended
	})
	if !synced || !answered {
		t.Fatalf("%s's socket ended before the room answered its token and sent the document (answered %t, synced %t): %v\n%s",
			p.login, answered, synced, p.ending(socket), process.Output.String())
	}
	if scope != "read-write" {
		t.Fatalf("the room answered the token of %s's socket with the scope %q, want read-write:\n%s", p.login, scope, process.Output.String())
	}
}

func (p *statusPeer) current() *statusSocket {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.socket
}

func (p *statusPeer) ending(s *statusSocket) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return s.readErr
}

func (p *statusPeer) frame(kind uint64, body []byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(p.artifactID)
		encoder.WriteVarUint(kind)
		encoder.WriteRaw(body)
	})
}

func (p *statusPeer) write(s *statusSocket, message []byte, edit *keptEdit) (int, error) {
	frame, err := readRoomFrame(message)
	if err != nil {
		return 0, fmt.Errorf("read the frame the browser sends: %w", err)
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	p.mu.Lock()
	at := len(s.trace)
	s.trace = append(s.trace, traceFrame{sent: true, frame: frame})
	if frame.answeredWithStatus() {
		if edit != nil {
			edit.carried = append(edit.carried, carriedFrame{socket: s, index: s.answered})
		}
		s.answered++
	}
	s.changedLocked()
	p.mu.Unlock()
	return at, s.conn.WriteMessage(gws.BinaryMessage, message)
}

func (p *statusPeer) read(s *statusSocket) {
	defer close(s.stopped)
	for {
		_, message, err := s.conn.ReadMessage()
		if err != nil {
			p.end(s, err, nil)
			return
		}
		frame, err := readRoomFrame(message)
		if err != nil {
			p.end(s, nil, fmt.Errorf("read a frame the room sent: %w", err))
			return
		}
		var reply []byte
		if frame.kind == roomMessageSync {
			if reply, err = p.apply(message); err != nil {
				p.end(s, nil, fmt.Errorf("apply a sync frame the room sent: %w", err))
				return
			}
		}
		p.mu.Lock()
		s.trace = append(s.trace, traceFrame{frame: frame})
		s.changedLocked()
		p.mu.Unlock()
		if frame.kind == roomMessageSync && frame.syncKind == ygsync.MsgSyncStep1 && reply != nil {
			_, _ = p.write(s, p.frame(roomMessageSync, reply), nil)
		}
	}
}

func (p *statusPeer) apply(message []byte) ([]byte, error) {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadVarUint(); err != nil {
		return nil, err
	}
	return ygsync.ApplySyncMessage(p.doc, decoder.RemainingBytes(), nil)
}

func (p *statusPeer) end(s *statusSocket, readErr, failure error) {
	if failure != nil {
		_ = s.conn.Close()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s.ended, s.readErr, s.failure = true, readErr, failure
	s.changedLocked()
}

func (s *statusSocket) changedLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (p *statusPeer) awaitSocket(t *testing.T, s *statusSocket, what string, holds func() (string, bool)) {
	t.Helper()
	var failure error
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if s.failure != nil {
			failure = s.failure
			return failure.Error(), true, s.changed
		}
		reading, held := holds()
		return reading, held, s.changed
	})
	if failure != nil {
		t.Fatalf("%s's socket: %v", p.login, failure)
	}
}

func (p *statusPeer) send(t *testing.T, marker string) *keptEdit {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: marker}}})
		changeErr = pmdoc.Update(txn, fragment, tree)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("append %s to the browser's document: %v (an update of %d bytes)", marker, changeErr, len(update))
	}
	edit := &keptEdit{marker: marker, update: update}
	p.mu.Lock()
	p.edits = append(p.edits, edit)
	socket := p.socket
	p.mu.Unlock()
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(update)), edit); err != nil {
		t.Fatalf("send the browser's edit %s: %v", marker, err)
	}
	return edit
}

func (p *statusPeer) barrier(t *testing.T) {
	t.Helper()
	s := p.current()
	query, err := p.write(s, p.frame(roomMessageQueryAwareness, nil), nil)
	if err != nil {
		t.Fatalf("send the room a QueryAwareness: %v", err)
	}
	answered := false
	p.awaitSocket(t, s, "the room's awareness in answer to the browser's QueryAwareness", func() (string, bool) {
		for _, message := range s.trace[query+1:] {
			if !message.sent && message.frame.kind == roomMessageAwareness {
				answered = true
			}
		}
		return fmt.Sprintf("%d frames after the query", len(s.trace)-query-1), answered || s.ended
	})
	if !answered {
		t.Fatalf("the browser's socket ended before the room answered its QueryAwareness: %v", p.ending(s))
	}
}

func (p *statusPeer) announceBarrier(t *testing.T) (uint64, map[string]any) {
	t.Helper()
	p.mu.Lock()
	p.barriers++
	clock := p.barriers
	socket := p.socket
	p.mu.Unlock()
	state := map[string]any{"barrier": clock}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the browser's barrier: %v", err)
	}
	update := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(1)
		encoder.WriteVarUint(statusPeerAwarenessClient)
		encoder.WriteVarUint(clock)
		encoder.WriteVarString(string(encoded))
	})
	body := encoding.EncodeBytes(func(encoder *encoding.Encoder) { encoder.WriteVarBytes(update) })
	if _, err := p.write(socket, p.frame(roomMessageAwareness, body), nil); err != nil {
		t.Fatalf("send the browser's barrier: %v", err)
	}
	return statusPeerAwarenessClient, state
}

func requireUnrelayed(t *testing.T, browser *statusPeer, other *docstest.Peer, edit *keptEdit) {
	t.Helper()
	client, state := browser.announceBarrier(t)
	if err := other.AwaitAwareness(t, holdsState(client, state)); err != nil {
		t.Fatalf("the other editor never received the barrier the browser announced after its edit %s: %v", edit.marker, err)
	}
	if text := markdown(other); strings.Contains(text, edit.marker) {
		t.Fatalf("the other editor received the browser's edit %s while the store did not hold it: its copy reads %q", edit.marker, text)
	}
}

func (p *statusPeer) awaitEnd(t *testing.T) {
	t.Helper()
	s := p.current()
	p.awaitSocket(t, s, "the browser's socket to end", func() (string, bool) {
		return fmt.Sprintf("%d frames sent and read", len(s.trace)), s.ended
	})
}

func (p *statusPeer) reconnect(t *testing.T, process *dispatchProcess) {
	t.Helper()
	last := p.current()
	_ = last.conn.Close()
	testwait.Receive(t, "the reader of the browser's last socket to stop", last.stopped)
	p.connect(t, process)
}

func (p *statusPeer) resendUnacknowledged(t *testing.T) []*keptEdit {
	t.Helper()
	p.mu.Lock()
	states := socketStates{}
	var unacknowledged []*keptEdit
	var err error
	for _, edit := range p.edits {
		var state editState
		if state, err = states.edit(edit); err != nil {
			break
		}
		if state != editAcknowledged {
			edit.resent = true
			unacknowledged = append(unacknowledged, edit)
		}
	}
	socket := p.socket
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range unacknowledged {
		if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(edit.update)), edit); err != nil {
			t.Fatalf("send the browser's edit %s again: %v", edit.marker, err)
		}
	}
	return unacknowledged
}

type socketStates map[*statusSocket][]editState

func (states socketStates) of(s *statusSocket) ([]editState, error) {
	if read, ok := states[s]; ok {
		return read, nil
	}
	read, err := pairStatuses(s.trace, s.ended)
	if err != nil {
		return nil, fmt.Errorf("pair the SyncStatus frames of the browser's socket: %w", err)
	}
	states[s] = read
	return read, nil
}

func (states socketStates) frames(edit *keptEdit) ([]editState, error) {
	read := make([]editState, 0, len(edit.carried))
	for _, frame := range edit.carried {
		socket, err := states.of(frame.socket)
		if err != nil {
			return nil, err
		}
		read = append(read, socket[frame.index])
	}
	return read, nil
}

func (states socketStates) edit(edit *keptEdit) (editState, error) {
	frames, err := states.frames(edit)
	if err != nil {
		return "", err
	}
	if slices.Contains(frames, editAcknowledged) {
		return editAcknowledged, nil
	}
	if len(frames) == 0 {
		return editPending, nil
	}
	return frames[len(frames)-1], nil
}

func (p *statusPeer) state(t *testing.T, edit *keptEdit) editState {
	t.Helper()
	p.mu.Lock()
	state, err := socketStates{}.edit(edit)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (p *statusPeer) frameStates(t *testing.T, edit *keptEdit) []editState {
	t.Helper()
	p.mu.Lock()
	states, err := socketStates{}.frames(edit)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return states
}

func (p *statusPeer) answer(t *testing.T, edit *keptEdit) editState {
	t.Helper()
	p.mu.Lock()
	last := edit.carried[len(edit.carried)-1].socket
	p.mu.Unlock()
	var state editState
	var err error
	p.awaitSocket(t, last, fmt.Sprintf("the room's answer to the browser's edit %s", edit.marker), func() (string, bool) {
		if state, err = (socketStates{}).edit(edit); err != nil {
			return err.Error(), true
		}
		return string(state), state != editPending
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (p *statusPeer) awaitHandshake(t *testing.T) editState {
	t.Helper()
	s := p.current()
	var state editState
	var err error
	p.awaitSocket(t, s, "the room's answer to the SyncStep2 of the browser's handshake", func() (string, bool) {
		var states []editState
		if states, err = (socketStates{}).of(s); err != nil {
			return err.Error(), true
		}
		if len(states) == 0 {
			return "no SyncStep2 sent", s.ended
		}
		state = states[0]
		return string(state), state != editPending
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

type browserTally struct {
	acknowledged, notStored, noAnswer, pending int
	ended                                      bool
}

func (p *statusPeer) tallyLocked() (browserTally, error) {
	states := socketStates{}
	tally := browserTally{ended: p.socket.ended}
	for _, edit := range p.edits {
		state, err := states.edit(edit)
		if err != nil {
			return tally, err
		}
		switch state {
		case editAcknowledged:
			tally.acknowledged++
		case editNotStored:
			tally.notStored++
		case editNoAnswer:
			tally.noAnswer++
		case editPending:
			tally.pending++
		}
	}
	return tally, nil
}

func (p *statusPeer) tally(t *testing.T) browserTally {
	t.Helper()
	p.mu.Lock()
	tally, err := p.tallyLocked()
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return tally
}

func (p *statusPeer) awaitTally(t *testing.T, what string, holds func(browserTally) bool) browserTally {
	t.Helper()
	var tally browserTally
	var err error
	p.awaitSocket(t, p.current(), what, func() (string, bool) {
		if tally, err = p.tallyLocked(); err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("%+v", tally), holds(tally) || tally.ended
	})
	if err != nil {
		t.Fatal(err)
	}
	return tally
}

type editReading struct {
	marker string
	state  editState
	resent bool
}

func (p *statusPeer) readings(t *testing.T) []editReading {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	states := socketStates{}
	readings := make([]editReading, 0, len(p.edits))
	for _, edit := range p.edits {
		state, err := states.edit(edit)
		if err != nil {
			t.Fatal(err)
		}
		readings = append(readings, editReading{marker: edit.marker, state: state, resent: edit.resent})
	}
	return readings
}

func (p *statusPeer) sendSkipping(t *testing.T, marker string, skip bool) *keptEdit {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: marker}}})
		changeErr = pmdoc.Update(txn, fragment, tree)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("append %s: %v", marker, changeErr)
	}
	edit := &keptEdit{marker: marker, update: update}
	p.mu.Lock()
	p.edits = append(p.edits, edit)
	socket := p.socket
	p.mu.Unlock()
	if skip {
		return edit
	}
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(update)), edit); err != nil {
		t.Fatalf("send %s: %v", marker, err)
	}
	return edit
}
