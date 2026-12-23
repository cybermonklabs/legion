package main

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

	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	roomMessageSync           = 0
	roomMessageAwareness      = 1
	roomMessageAuth           = 2
	roomMessageQueryAwareness = 3
	roomMessageStateless      = 5
	roomMessageSyncStatus     = 8
)

const (
	roomAuthToken            = 0
	roomAuthPermissionDenied = 1
	roomAuthAuthenticated    = 2
)

type roomFrame struct {
	document  string
	kind      uint64
	syncKind  uint64
	applied   bool
	stateless string
	scope     string
}

func (frame roomFrame) answeredWithStatus() bool {
	return frame.kind == roomMessageSync && (frame.syncKind == ygsync.MsgSyncStep2 || frame.syncKind == ygsync.MsgUpdate)
}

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

type traceFrame struct {
	sent  bool
	frame roomFrame
}

type editState string

const (
	editAcknowledged editState = "acknowledged"
	editNotStored    editState = "not-stored"
	editNoAnswer     editState = "no-answer"
	editPending      editState = "pending"
)

func pairStatuses(trace []traceFrame, ended bool) ([]editState, error) {
	var states []editState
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

type traceSocketEnd struct {
	ended       bool
	closeCode   int
	closeReason string
}

type statusTrace struct {
	frames []traceFrame
	end    traceSocketEnd
	expect []editState
}

var capturedAt = regexp.MustCompile(`^# captured at [0-9a-f]{40} with \S+ \S+ by TestCaptureTheStatusFrameFixtures$`)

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
		owed     string
		owing    bool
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

func closeFrameCode(code int) bool {
	return code >= 1000 && code <= 4999 && code != 1005 && code != 1006 && code != 1015
}

func refusedAtTheEnd(frames []traceFrame) (bool, error) {
	refused := false
	for index, message := range frames {
		if message.frame.kind != roomMessageStateless {
			continue
		}
		if message.sent || index != len(frames)-2 || frames[index+1].sent || frames[index+1].frame.kind != roomMessageSyncStatus || frames[index+1].frame.applied {
			return false, fmt.Errorf("message %d is a stateless message, which the room sends only right before the SyncStatus of 0 that ends the trace", index+1)
		}
		payload, prefixed := strings.CutPrefix(message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix)
		var pairs [][]uint64
		if !prefixed || json.Unmarshal([]byte(payload), &pairs) != nil || len(pairs) == 0 || slices.ContainsFunc(pairs, func(pair []uint64) bool { return len(pair) != 2 }) {
			return false, fmt.Errorf("message %d, the stateless message %q, is not %s and then a JSON array of [client, clock] pairs", index+1, message.frame.stateless, contracts.DocumentUpdateRefusedMessagePrefix)
		}
		refused = true
	}
	return refused, nil
}

type traceEnd struct {
	traceSocketEnd
	refused bool
}

var refusalEnd = traceEnd{
	traceSocketEnd: traceSocketEnd{
		ended:       true,
		closeCode:   contracts.DocumentTooLargeCloseCode,
		closeReason: contracts.DocumentUpdateRefusedCloseReason,
	},
	refused: true,
}

var capturedTraceEnds = map[string]traceEnd{
	"edit-answered-0":        {},
	"edit-answered-1":        {},
	"query-awareness":        {},
	"room-sync":              {},
	"owed-status-at-the-end": {traceSocketEnd: traceSocketEnd{ended: true}},
	"edit-parks":             {},
	"edit-refused":           refusalEnd,
	"step2-refused":          refusalEnd,
}

// The status peer pairs each SyncStatus with the frame it answers and checks the expected socket
// end and refusal message against the saved records.
func TestTheStatusPeerReadsEachCapturedTrace(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob(filepath.Join("testdata", "status-frames", "*.trace"))
	if err != nil {
		t.Fatalf("list the traces: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("testdata/status-frames holds no trace")
	}
	for name := range capturedTraceEnds {
		if !slices.Contains(paths, filepath.Join("testdata", "status-frames", name+".trace")) {
			t.Errorf("testdata/status-frames holds no %s.trace", name)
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
