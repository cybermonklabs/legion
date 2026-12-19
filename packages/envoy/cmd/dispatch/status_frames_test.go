package main

// A peer that reads a document room's SyncStatus frames reads them with the pure functions of this
// file: readRoomFrame reads one Hocuspocus message, and pairStatuses pairs each SyncStatus the room
// sent with the frame it answers. The file has no build line, so the functions are checked in every
// build against frames ygo's server really wrote: the traces of testdata/status-frames, which
// internal/dispatch/docs' TestCaptureTheStatusFrameFixtures captured, readStatusTrace reads, and
// packages/proof-editor/tests/refusal-trace.test.ts reads too. A trace holds each message as hex,
// the payload of each stateless message the room sent again as a JSON string, and how the socket
// ended, with the code and reason of the room's close frame (readStatusTrace).

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The Hocuspocus message types of a document socket: the type that follows the document's name in
// each message (cybermonklabs/ygo provider/websocket/server.go). The room writes sync, awareness,
// auth, stateless and SyncStatus messages to a page, its stateless messages the refusal message it
// sends before a refused frame's SyncStatus and its close among them, and a page writes sync,
// awareness, auth and QueryAwareness messages to the room; readRoomFrame reads no other type.
const (
	roomMessageSync           = 0
	roomMessageAwareness      = 1
	roomMessageAuth           = 2
	roomMessageQueryAwareness = 3
	roomMessageStateless      = 5
	roomMessageSyncStatus     = 8
)

// The sub-kinds of an auth message: a page's token, and the room's two answers to it.
const (
	roomAuthToken            = 0
	roomAuthPermissionDenied = 1
	roomAuthAuthenticated    = 2
)

// roomFrame is one Hocuspocus message of a document socket, as readRoomFrame reads it.
type roomFrame struct {
	// document is the name the message carries, the document's artifact ID.
	document string
	// kind is the message's Hocuspocus type (roomMessageSync and the others).
	kind uint64
	// syncKind is a sync message's sub-kind: ygsync.MsgSyncStep1, MsgSyncStep2 or MsgUpdate.
	syncKind uint64
	// applied is a SyncStatus's flag: true for 1, false for 0.
	applied bool
	// stateless is a type-5 message's VarString payload.
	stateless string
	// scope is the scope the room's grant of a page's token names (an auth message of kind
	// roomAuthAuthenticated), "read-write" or "readonly", and empty for every other message.
	scope string
}

// answeredWithStatus is whether the room answers frame, sent by a page, with one SyncStatus: a
// sync SyncStep2 or a sync Update, the frames the editor counts as it writes them (frameWritten,
// packages/dispatch/web/src/features/doc/pending-sync.ts).
func (frame roomFrame) answeredWithStatus() bool {
	return frame.kind == roomMessageSync && (frame.syncKind == ygsync.MsgSyncStep2 || frame.syncKind == ygsync.MsgUpdate)
}

// readRoomFrame reads message, one whole binary websocket message of a document socket, as a
// Hocuspocus message: the document's name, the message type, and the body of that type, read
// through ygo's lib0 encoding as docstest's peer reads the room's messages. A sync message carries
// its sub-kind and its payload, an awareness message its update, an auth message its sub-kind and
// text, a stateless message its payload, a VarString, a QueryAwareness nothing, and a SyncStatus
// its flag, a VarUint. It fails on a message it cannot read whole: one of a type no document
// socket carries, one cut short, a sync message of another sub-kind, an awareness update that does
// not decode, an auth message of another sub-kind, a SyncStatus whose flag is neither 0 nor 1, and
// one with bytes after its body.
func readRoomFrame(message []byte) (roomFrame, error) {
	decoder := encoding.NewDecoder(message)
	document, err := decoder.ReadVarString()
	if err != nil {
		return roomFrame{}, fmt.Errorf("read the document's name: %w", err)
	}
	kind, err := decoder.ReadVarUint()
	if err != nil {
		return roomFrame{}, fmt.Errorf("read the message type: %w", err)
	}
	frame := roomFrame{document: document, kind: kind}
	switch kind {
	case roomMessageSync:
		if frame.syncKind, err = decoder.ReadVarUint(); err != nil {
			return roomFrame{}, fmt.Errorf("read the sync message's kind: %w", err)
		}
		switch frame.syncKind {
		case ygsync.MsgSyncStep1, ygsync.MsgSyncStep2, ygsync.MsgUpdate:
		default:
			return roomFrame{}, fmt.Errorf("a sync message of kind %d, which is no SyncStep1, SyncStep2 or Update", frame.syncKind)
		}
		if _, err := decoder.ReadVarBytes(); err != nil {
			return roomFrame{}, fmt.Errorf("read the payload of a sync message of kind %d: %w", frame.syncKind, err)
		}
	case roomMessageAwareness:
		update, err := decoder.ReadVarBytes()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the awareness update: %w", err)
		}
		if err := readAwarenessUpdate(update); err != nil {
			return roomFrame{}, fmt.Errorf("read the awareness update: %w", err)
		}
	case roomMessageAuth:
		authKind, err := decoder.ReadVarUint()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the auth message's kind: %w", err)
		}
		switch authKind {
		case roomAuthToken, roomAuthPermissionDenied, roomAuthAuthenticated:
		default:
			return roomFrame{}, fmt.Errorf("an auth message of kind %d, which is no token, refusal or grant", authKind)
		}
		text, err := decoder.ReadVarString()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the text of an auth message of kind %d: %w", authKind, err)
		}
		if authKind == roomAuthAuthenticated {
			frame.scope = text
		}
	case roomMessageQueryAwareness:
	case roomMessageStateless:
		if frame.stateless, err = decoder.ReadVarString(); err != nil {
			return roomFrame{}, fmt.Errorf("read the stateless payload: %w", err)
		}
	case roomMessageSyncStatus:
		flag, err := decoder.ReadVarUint()
		if err != nil {
			return roomFrame{}, fmt.Errorf("read the SyncStatus's flag: %w", err)
		}
		if flag > 1 {
			return roomFrame{}, fmt.Errorf("a SyncStatus whose flag is %d, which is neither 1, applied, nor 0, not applied", flag)
		}
		frame.applied = flag == 1
	default:
		return roomFrame{}, fmt.Errorf("a message of type %d, which no document socket carries", kind)
	}
	if left := decoder.Remaining(); left > 0 {
		return roomFrame{}, fmt.Errorf("%d bytes after the body of a message of type %d", left, kind)
	}
	return frame, nil
}

// readAwarenessUpdate reads update as y-protocols encodes an awareness update - a count, then each
// client's ID, clock and state JSON - and fails unless it reads exactly that.
func readAwarenessUpdate(update []byte) error {
	decoder := encoding.NewDecoder(update)
	clients, err := decoder.ReadVarUint()
	if err != nil {
		return fmt.Errorf("read the count of clients: %w", err)
	}
	for client := range clients {
		if _, err := decoder.ReadVarUint(); err != nil {
			return fmt.Errorf("read the ID of client %d of %d: %w", client+1, clients, err)
		}
		if _, err := decoder.ReadVarUint(); err != nil {
			return fmt.Errorf("read the clock of client %d of %d: %w", client+1, clients, err)
		}
		if _, err := decoder.ReadVarString(); err != nil {
			return fmt.Errorf("read the state of client %d of %d: %w", client+1, clients, err)
		}
	}
	if left := decoder.Remaining(); left > 0 {
		return fmt.Errorf("%d bytes after the update's %d clients", left, clients)
	}
	return nil
}

// traceFrame is one message of a socket's trace: whether the peer sent it or read it, and the
// message as readRoomFrame reads it.
type traceFrame struct {
	sent  bool
	frame roomFrame
}

// editState is the state of one frame a peer sent that the room answers with a SyncStatus. Its
// values are the words of a trace's expect lines.
type editState string

const (
	// editAcknowledged: a SyncStatus of 1 was paired with the frame.
	editAcknowledged editState = "acknowledged"
	// editNotStored: a SyncStatus of 0 was paired with the frame.
	editNotStored editState = "not-stored"
	// editNoAnswer: the socket ended before a SyncStatus was paired with the frame.
	editNoAnswer editState = "no-answer"
	// editPending: no SyncStatus has been paired with the frame, and the socket is still open.
	editPending editState = "pending"
)

// pairStatuses gives the state of each frame a peer sent that the room answers with a SyncStatus
// (roomFrame.answeredWithStatus), in the order sent, for trace, the frames the peer sent and read,
// in order, and ended, whether the socket has ended. It pairs each SyncStatus the peer read with
// the oldest frame sent before it that no SyncStatus has been paired with yet, first in, first
// out, as the editor pairs them (frameReceived,
// packages/dispatch/web/src/features/doc/pending-sync.ts). A frame left unpaired has no answer when
// the socket has ended and is pending while it is open. Every other message pairs with nothing,
// the refusal message the room sends before a refused frame's SyncStatus of 0 among them. A
// SyncStatus with no such frame to pair is an error: the room answered a frame the peer did not
// send, or the trace lost one.
func pairStatuses(trace []traceFrame, ended bool) ([]editState, error) {
	var states []editState
	// unpaired holds the index in states of each frame no SyncStatus has been paired with yet,
	// oldest first.
	var unpaired []int
	for index, message := range trace {
		switch {
		case message.sent && message.frame.answeredWithStatus():
			unpaired = append(unpaired, len(states))
			states = append(states, "")
		case !message.sent && message.frame.kind == roomMessageSyncStatus:
			if len(unpaired) == 0 {
				return nil, fmt.Errorf("message %d of the trace is a SyncStatus (applied %t) with no frame sent before it left to pair it with", index+1, message.frame.applied)
			}
			state := editNotStored
			if message.frame.applied {
				state = editAcknowledged
			}
			states[unpaired[0]] = state
			unpaired = unpaired[1:]
		}
	}
	for _, index := range unpaired {
		states[index] = editPending
		if ended {
			states[index] = editNoAnswer
		}
	}
	return states, nil
}

// traceSocketEnd is how a trace's socket ended: whether the server ended it or the capture stopped
// reading with it open, and the code and reason of the close frame the room ended it with, 0 and
// empty where the socket is open or ended with no close frame.
type traceSocketEnd struct {
	ended       bool
	closeCode   int
	closeReason string
}

// statusTrace is one file of testdata/status-frames: every message one socket sent and read, in
// order, how the socket ended, and the expected state of each frame the socket sent that the room
// answers with a SyncStatus, in the order sent.
type statusTrace struct {
	frames []traceFrame
	end    traceSocketEnd
	expect []editState
}

// capturedAt is the comment a trace names its capture in: the commit, as a whole commit ID, and
// the ygo module and version the frames were captured with.
var capturedAt = regexp.MustCompile(`^# captured at [0-9a-f]{40} with \S+ \S+ by TestCaptureTheStatusFrameFixtures$`)

// readStatusTrace reads the trace at path and reads each of its messages with readRoomFrame. The
// file is one item per line: the comment "# status-frames trace <name>", name being the file's
// own, first; a comment naming its capture (capturedAt); other comments, which start with "#"; a
// "sent <hex>" or "read <hex>" line for each message, in lowercase hex, and right after the read
// line of each stateless message the room sent, a "stateless <payload>" line holding the payload
// that message carries as a JSON string, as encoding/json writes it, which JSON.parse reads the
// same; one end line after them, "end open", "end closed" for a socket that ended with no close
// frame, or "end closed <code> <reason>" for one the room closed with a close frame (readEnd); and
// an "expect <state>" line for each frame the room answers with a SyncStatus, after that. It fails
// on any other line, a line out of that order, a message readRoomFrame cannot read, messages
// naming more than one document, and a stateless line that is missing or that holds another
// payload than its message's.
func readStatusTrace(path string) (statusTrace, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return statusTrace{}, err
	}
	name := strings.TrimSuffix(filepath.Base(path), ".trace")
	var (
		trace    statusTrace
		ends     int
		captured bool
		document string
		// owed is the payload of the stateless message on the line before, whose stateless line
		// must come next; owing is whether one is owed.
		owed  string
		owing bool
	)
	number := 0
	for line := range strings.Lines(string(content)) {
		number++
		line = strings.TrimSuffix(line, "\n")
		word, rest, _ := strings.Cut(line, " ")
		if owing && word != "stateless" {
			return statusTrace{}, fmt.Errorf("%s:%d: the stateless message of line %d has no stateless line after it", path, number, number-1)
		}
		switch {
		case number == 1:
			if line != "# status-frames trace "+name {
				return statusTrace{}, fmt.Errorf("%s:1: %q is not the comment \"# status-frames trace %s\"", path, line, name)
			}
		case capturedAt.MatchString(line):
			captured = true
		case strings.HasPrefix(line, "#"):
		case word == "sent" || word == "read":
			if ends > 0 {
				return statusTrace{}, fmt.Errorf("%s:%d: a message after the end line", path, number)
			}
			if rest != strings.ToLower(rest) {
				return statusTrace{}, fmt.Errorf("%s:%d: the message is not in lowercase hex", path, number)
			}
			message, err := hex.DecodeString(rest)
			if err != nil {
				return statusTrace{}, fmt.Errorf("%s:%d: read the message's hex: %w", path, number, err)
			}
			frame, err := readRoomFrame(message)
			if err != nil {
				return statusTrace{}, fmt.Errorf("%s:%d: read the message %s: %w", path, number, rest, err)
			}
			if document == "" {
				document = frame.document
			}
			if frame.document != document {
				return statusTrace{}, fmt.Errorf("%s:%d: the message names document %q, and the trace's first message %q", path, number, frame.document, document)
			}
			trace.frames = append(trace.frames, traceFrame{sent: word == "sent", frame: frame})
			owing, owed = word == "read" && frame.kind == roomMessageStateless, frame.stateless
		case word == "stateless":
			if !owing {
				return statusTrace{}, fmt.Errorf("%s:%d: a stateless line after no stateless message the room sent", path, number)
			}
			var payload string
			if err := json.Unmarshal([]byte(rest), &payload); err != nil {
				return statusTrace{}, fmt.Errorf("%s:%d: read the stateless line's payload as a JSON string: %w", path, number, err)
			}
			if written, err := json.Marshal(payload); err != nil || string(written) != rest || payload != owed {
				return statusTrace{}, fmt.Errorf("%s:%d: the stateless line holds %s, and its message's payload written as JSON is %q", path, number, rest, owed)
			}
			owing = false
		case word == "end":
			ends++
			if ends > 1 {
				return statusTrace{}, fmt.Errorf("%s:%d: a second end line", path, number)
			}
			if trace.end, err = readEnd(rest); err != nil {
				return statusTrace{}, fmt.Errorf("%s:%d: %w", path, number, err)
			}
		case word == "expect":
			if ends == 0 {
				return statusTrace{}, fmt.Errorf("%s:%d: an expect line before the end line", path, number)
			}
			state := editState(rest)
			if !slices.Contains([]editState{editAcknowledged, editNotStored, editNoAnswer, editPending}, state) {
				return statusTrace{}, fmt.Errorf("%s:%d: %q is no state a trace expects", path, number, rest)
			}
			trace.expect = append(trace.expect, state)
		default:
			return statusTrace{}, fmt.Errorf("%s:%d: %q is no line of a trace", path, number, line)
		}
	}
	switch {
	case number == 0:
		return statusTrace{}, fmt.Errorf("%s is empty", path)
	case owing:
		return statusTrace{}, fmt.Errorf("%s:%d: the stateless message has no stateless line after it", path, number)
	case !captured:
		return statusTrace{}, fmt.Errorf("%s has no comment naming its capture", path)
	case ends == 0:
		return statusTrace{}, fmt.Errorf("%s has no end line", path)
	case len(trace.frames) == 0:
		return statusTrace{}, errors.New(path + " holds no message")
	}
	return trace, nil
}

// readEnd reads what follows "end " on a trace's end line: "open", a socket still open when the
// capture stopped reading; "closed", a socket that ended with no close frame; or "closed <code>
// <reason>", a socket the room closed with a close frame of that code, in decimal, and reason,
// one word of printable ASCII. A code no close frame carries is refused (closeFrameCode).
func readEnd(rest string) (traceSocketEnd, error) {
	switch rest {
	case "open":
		return traceSocketEnd{}, nil
	case "closed":
		return traceSocketEnd{ended: true}, nil
	}
	frame, framed := strings.CutPrefix(rest, "closed ")
	codeText, reason, both := strings.Cut(frame, " ")
	code, codeErr := strconv.Atoi(codeText)
	switch {
	case !framed || !both:
		return traceSocketEnd{}, fmt.Errorf("%q is no end line", "end "+rest)
	case codeErr != nil || strconv.Itoa(code) != codeText || !closeFrameCode(code):
		return traceSocketEnd{}, fmt.Errorf("the end line's %q is no code a close frame carries, in decimal", codeText)
	case reason == "" || strings.ContainsFunc(reason, func(r rune) bool { return r < '!' || r > '~' }):
		return traceSocketEnd{}, fmt.Errorf("the end line's close reason %q is not one word of printable ASCII", reason)
	}
	return traceSocketEnd{ended: true, closeCode: code, closeReason: reason}, nil
}

// closeFrameCode is whether code is one a close frame carries: from 1000 to 4999, but for 1005,
// 1006 and 1015, which RFC 6455 (section 7.4.1) keeps for an endpoint to report a close frame with
// no code, a connection that ended with no close frame, and a failed TLS handshake.
func closeFrameCode(code int) bool {
	return code >= 1000 && code <= 4999 && code != 1005 && code != 1006 && code != 1015
}

// refusedAtTheEnd is whether frames end as the room's refusal of a frame ends a socket's trace:
// the refusal message (contracts.DocumentUpdateRefusedMessagePrefix, then a JSON array of one or
// more [client, clock] pairs), then the refused frame's SyncStatus of 0, both read from the room.
// It fails on a refusal message anywhere else, and on one whose pairs do not read. It passes over
// every other stateless message: the room sends others, and a page that does not know a payload
// ignores it.
func refusedAtTheEnd(frames []traceFrame) (bool, error) {
	refused := false
	for index, message := range frames {
		if message.frame.kind != roomMessageStateless {
			continue
		}
		payload, prefixed := strings.CutPrefix(message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix)
		if !prefixed {
			continue
		}
		if message.sent || index != len(frames)-2 || frames[index+1].sent || frames[index+1].frame.kind != roomMessageSyncStatus || frames[index+1].frame.applied {
			return false, fmt.Errorf("message %d is the refusal message, which the room sends only right before the SyncStatus of 0 that ends the trace", index+1)
		}
		var pairs [][]uint64
		if json.Unmarshal([]byte(payload), &pairs) != nil || len(pairs) == 0 || slices.ContainsFunc(pairs, func(pair []uint64) bool { return len(pair) != 2 }) {
			return false, fmt.Errorf("message %d, the refusal message %q, is not %s and then a JSON array of [client, clock] pairs", index+1, message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix)
		}
		refused = true
	}
	return refused, nil
}

// traceEnd is what a trace shows of its socket's end beside its expect lines: how the socket
// ended, with the code and reason of the close frame the room ended it with, and whether the room
// refused a frame of it (refusedAtTheEnd).
type traceEnd struct {
	traceSocketEnd
	refused bool
}

// refusalEnd is the end of a socket whose frame the room refused: the refusal message and the
// frame's SyncStatus of 0, then the close 4413 DOC_UPDATE_REFUSED.
var refusalEnd = traceEnd{
	traceSocketEnd: traceSocketEnd{
		ended:       true,
		closeCode:   contracts.DocumentTooLargeCloseCode,
		closeReason: contracts.DocumentUpdateRefusedCloseReason,
	},
	refused: true,
}

// capturedTraceEnds is the end each trace of testdata/status-frames shows, by name. A trace it
// names nothing of, and one it names that the directory lacks, fail
// TestTheStatusPeerReadsEachCapturedTrace.
var capturedTraceEnds = map[string]traceEnd{
	"edit-answered-0": {},
	"edit-answered-1": {},
	"query-awareness": {},
	"room-sync":       {},
	// The room's close of a room it evicts drops each socket with no close frame.
	"owed-status-at-the-end": {traceSocketEnd: traceSocketEnd{ended: true}},
	// A parked edit is answered 1, as an earlier build answers it: no refusal and no close.
	"edit-parks":    {},
	"edit-refused":  refusalEnd,
	"step2-refused": refusalEnd,
}

// The status peer reads each frame ygo's server wrote, and each frame its page sent, in the
// traces TestCaptureTheStatusFrameFixtures captured, pairs the room's SyncStatus frames with the
// frames they answer into each trace's expect lines, and reads each trace's end as
// capturedTraceEnds names it: how the socket ended, with the room's close frame, and the refusal
// message before a refused frame's SyncStatus of 0.
func TestTheStatusPeerReadsEachCapturedTrace(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("testdata", "status-frames", "*.trace"))
	if err != nil {
		t.Fatalf("list the traces: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("testdata/status-frames holds no trace; internal/dispatch/docs' TestCaptureTheStatusFrameFixtures captures them")
	}
	for name := range capturedTraceEnds {
		if !slices.Contains(paths, filepath.Join("testdata", "status-frames", name+".trace")) {
			t.Errorf("testdata/status-frames holds no %s.trace, which capturedTraceEnds names; internal/dispatch/docs' TestCaptureTheStatusFrameFixtures captures it", name)
		}
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".trace")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, named := capturedTraceEnds[name]
			if !named {
				t.Fatalf("capturedTraceEnds names nothing of %s; name the end it shows", path)
			}
			trace, err := readStatusTrace(path)
			if err != nil {
				t.Fatal(err)
			}
			states, err := pairStatuses(trace.frames, trace.end.ended)
			if err != nil {
				t.Fatalf("pair the trace's SyncStatus frames: %v", err)
			}
			if !slices.Equal(states, trace.expect) {
				t.Errorf("the trace's frames pair to %q, and its expect lines are %q", states, trace.expect)
			}
			refused, err := refusedAtTheEnd(trace.frames)
			if err != nil {
				t.Fatalf("read the trace's refusal: %v", err)
			}
			if got := (traceEnd{traceSocketEnd: trace.end, refused: refused}); got != want {
				t.Errorf("the trace ends as %+v, and capturedTraceEnds names %+v", got, want)
			}
		})
	}
}

// A room can send a page a stateless message of its own at the head of each answer to the page's
// SyncStep1. refusedAtTheEnd passes over a payload it does not know, so a trace that holds one
// reads as it would without it: not refused after an answer, and refused where the refusal message
// and its SyncStatus of 0 end it.
func TestRefusedAtTheEndPassesOverAStatelessMessageItDoesNotKnow(t *testing.T) {
	t.Parallel()
	const document = "document"
	read := func(kind uint64, body func(*encoding.Encoder)) traceFrame {
		t.Helper()
		frame, err := readRoomFrame(encoding.EncodeBytes(func(encoder *encoding.Encoder) {
			encoder.WriteVarString(document)
			encoder.WriteVarUint(kind)
			body(encoder)
		}))
		if err != nil {
			t.Fatalf("read the room's message of type %d: %v", kind, err)
		}
		return traceFrame{frame: frame}
	}
	carrying := func(message []byte) func(*encoding.Encoder) {
		return func(encoder *encoding.Encoder) { encoder.WriteRaw(message) }
	}
	stateless := func(payload string) func(*encoding.Encoder) {
		return func(encoder *encoding.Encoder) { encoder.WriteVarString(payload) }
	}
	empty := crdt.New()
	step2, err := ygsync.EncodeSyncStep2(empty, ygsync.EncodeSyncStep1(empty))
	if err != nil {
		t.Fatal(err)
	}
	answer := []traceFrame{
		read(roomMessageSync, carrying(ygsync.EncodeSyncStep1(empty))),
		read(roomMessageStateless, stateless("a payload this reader does not know")),
		read(roomMessageSync, carrying(step2)),
	}
	sent := read(roomMessageSync, carrying(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(empty, nil))))
	sent.sent = true
	refusal := []traceFrame{
		sent,
		read(roomMessageStateless, stateless(contracts.DocumentUpdateRefusedMessagePrefix+"[[7,3]]")),
		read(roomMessageSyncStatus, func(encoder *encoding.Encoder) { encoder.WriteVarUint(0) }),
	}
	for _, row := range []struct {
		name    string
		frames  []traceFrame
		refused bool
	}{
		{name: "an answer the stateless message heads", frames: answer},
		{name: "that answer, then a refused edit", frames: slices.Concat(answer, refusal), refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refused, err := refusedAtTheEnd(row.frames)
			if err != nil || refused != row.refused {
				t.Fatalf("refusedAtTheEnd = %t, %v; want %t, no error", refused, err, row.refused)
			}
		})
	}
}
