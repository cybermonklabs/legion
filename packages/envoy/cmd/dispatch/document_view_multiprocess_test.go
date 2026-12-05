//go:build multiprocess

package main

// The document view across two processes (check d-document-view, plan section 4.1's rows marked
// MP and section 5): a reader subscribed on process A's live socket (GET /ws/live) to a document's
// `document` view reads the token the document's text read answers and the count of people editing
// it, then a frame at each change of either, on whichever process the change happens. Each row
// starts the two processes with startPair (startSettling for the row about unsettled text), drives
// them through the wire alone - HTTP, the live socket, the document socket and its follow route,
// the test hooks - and the test's own database handle, prints every frame it reads with when it
// read it and the times the check names (steps 2, 5, 6, 7 and 9), and fails past each bound.
//
// Nothing here reaches the server but through the wire and the helpers main already has, so a copy
// of this file into a tree of main compiles there and each row fails at its step (1): main's live
// socket serves no `document` view and refuses its subscribe INVALID_FRAME (the check's negative
// control).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// documentViewLive is the bound on a frame while both processes are healthy (R1): the frame of
	// an editor's join or leave and of a keystroke, steps 2, 5 and 6.
	documentViewLive = 2 * time.Second
	// documentViewRereadBound is the bound on the frame of a change whose every notice the
	// subscriber's process dropped: the watch's 5 s reread, and 2 s for its read and its send
	// (plan section 5, step 6).
	documentViewRereadBound = 7 * time.Second
	// documentViewKilledBound is the bound on a killed process's editors leaving the count (R1,
	// step 7).
	documentViewKilledBound = 30 * time.Second
	// documentViewPatience is how long a read the check sets no bound on waits, a subscription's
	// start or its refusal among them, before the row says it observed nothing. It is longer than
	// every bound above, so a frame that comes past its bound is still read, and the row names
	// how late it came.
	documentViewPatience = 60 * time.Second
	// documentViewSettle is each process's settle delay in the row about unsettled text: longer
	// than the whole row, so no keystroke of it settles into a version while the row reads it.
	documentViewSettle = 10 * time.Minute
	// documentViewServerURL is the server URL both processes of the refusal row are given
	// (DISPATCH_SERVER_URL): the origin a broker token's proof names in its htu, and the one a
	// process with a secrets broker needs (brokerTokenVerifier refuses an empty origin).
	documentViewServerURL = "https://dispatch.example"
	// documentFollowSuffix follows the document socket's path to make a follower's socket, with
	// the same query (contracts.DocumentFollowSocketSuffix, written out here so this file compiles
	// in a tree of main).
	documentFollowSuffix = "/follow"
)

// ───── the live socket's document view ──────────────────────────────────────

// documentViewFrame is one frame a live socket sent, as the row read it: its JSON, decoded into
// the members of a document view's frames and of a refusal, and when the socket's reader took it.
type documentViewFrame struct {
	Type      string          `json:"type"`
	Sub       string          `json:"sub"`
	Token     string          `json:"token"`
	Unsettled bool            `json:"unsettled"`
	Version   *int            `json:"version"`
	Editors   json.RawMessage `json:"editors"`
	Code      string          `json:"code"`

	raw string
	at  time.Time
}

// editors is the frame's editor count, and whether it is known: a number, or null while a live
// process of a build that reports no editors serves.
func (f documentViewFrame) editors() (int, bool) {
	var count *int
	if err := json.Unmarshal(f.Editors, &count); err != nil || count == nil {
		return 0, false
	}
	return *count, true
}

// documentViewSocket is one live socket a row subscribes document views on: every frame it is sent
// arrives on frames, in order, with the time its reader took it, until the socket ends (ended,
// then err). read is every frame the row has taken off frames, in order.
type documentViewSocket struct {
	name   string
	conn   *gws.Conn
	opened time.Time
	frames chan documentViewFrame
	ended  chan struct{}
	err    error
	read   []documentViewFrame
}

// openDocumentViews opens p's live socket under header and reads it until the test ends. name is
// what the row's lines call it.
func openDocumentViews(t *testing.T, p *dispatchProcess, name string, header http.Header) *documentViewSocket {
	t.Helper()
	conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live", header)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open %s: %v (%s)", name, err, status)
	}
	socket := &documentViewSocket{name: name, conn: conn, opened: time.Now(), frames: make(chan documentViewFrame, 256), ended: make(chan struct{})}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = conn.Close()
	})
	go func() {
		defer close(socket.ended)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				socket.err = err
				return
			}
			frame := documentViewFrame{raw: string(data), at: time.Now()}
			_ = json.Unmarshal(data, &frame)
			select {
			case socket.frames <- frame:
			case <-done:
				return
			}
		}
	}()
	return socket
}

// subscribe sends the socket a subscribe of sub to artifactID's document view, and answers when
// it was sent.
func (s *documentViewSocket) subscribe(t *testing.T, sub, artifactID string) time.Time {
	t.Helper()
	sent := time.Now()
	if err := s.conn.WriteJSON(map[string]any{"type": "subscribe", "sub": sub,
		"view": map[string]string{"kind": "document", "artifact_id": artifactID}}); err != nil {
		t.Fatalf("subscribe %s on %s to the document view of %s: %v", sub, s.name, artifactID, err)
	}
	return sent
}

// start subscribes sub to artifactID's document view and requires its answer to be the view's
// document_start.
func (s *documentViewSocket) start(t *testing.T, sub, artifactID, what string) documentViewFrame {
	t.Helper()
	frame := s.await(t, sub, s.subscribe(t, sub, artifactID), documentViewPatience, what)
	if frame.Type != "document_start" {
		t.Fatalf("%s: %s answered the subscribe of %s to the document view of %s with %s, want its document_start",
			what, s.name, sub, artifactID, frame.raw)
	}
	return frame
}

// await takes the socket's frames until the next one of sub, logging each frame it takes, and
// answers it. since is the change the frame answers: the frame must come within bound of it, and
// the row prints how long it took where bound is one the check sets. A frame of sub that comes
// later fails the row naming when it came; none within documentViewPatience, or the socket
// ending first, is a step that observed nothing (UNKNOWN).
func (s *documentViewSocket) await(t *testing.T, sub string, since time.Time, bound time.Duration, what string) documentViewFrame {
	t.Helper()
	patience := max(bound, documentViewPatience)
	giveUp := time.NewTimer(time.Until(since.Add(patience)))
	defer giveUp.Stop()
	for {
		var frame documentViewFrame
		select {
		case frame = <-s.frames:
		case <-s.ended:
			select {
			case frame = <-s.frames:
			default:
				t.Fatalf("%s: UNKNOWN: %s ended (%v) before it sent a frame of %s", what, s.name, s.err, sub)
			}
		case <-giveUp.C:
			t.Fatalf("%s: UNKNOWN: %s sent no frame of %s within %v", what, s.name, sub, patience)
		}
		s.read = append(s.read, frame)
		t.Logf("%s, %v after it opened, read %s", s.name, frame.at.Sub(s.opened).Round(time.Millisecond), frame.raw)
		if frame.Sub != sub || frame.Type == "heartbeat" {
			continue
		}
		took := frame.at.Sub(since).Round(time.Millisecond)
		if bound < documentViewPatience {
			t.Logf("%s: the frame of %s came %v after the change (bound %v)", what, sub, took, bound)
		}
		if took > bound {
			t.Fatalf("%s: %s read %s %v after the change, past the %v bound", what, s.name, frame.raw, took, bound)
		}
		return frame
	}
}

// requireDocumentFrame fails the row unless frame is a document frame: a change after the start.
func requireDocumentFrame(t *testing.T, what string, frame documentViewFrame) {
	t.Helper()
	if frame.Type != "document" {
		t.Fatalf("%s: read %s, want a document frame", what, frame.raw)
	}
}

// requireEditorCount fails the row unless frame counts want editors.
func requireEditorCount(t *testing.T, what string, frame documentViewFrame, want int) {
	t.Helper()
	if count, known := frame.editors(); !known || count != want {
		t.Fatalf("%s: %s carries editors %s, want %d", what, frame.raw, frame.Editors, want)
	}
}

// requireUnknownEditors fails the row unless frame says its editor count is not known: editors
// null.
func requireUnknownEditors(t *testing.T, what string, frame documentViewFrame) {
	t.Helper()
	if _, known := frame.editors(); known || string(frame.Editors) != "null" {
		t.Fatalf("%s: %s carries editors %s, want null", what, frame.raw, frame.Editors)
	}
}

// ───── the text read ────────────────────────────────────────────────────────

// documentViewText is what GET /api/v1/artifacts/{id}/text answers that a document view carries.
type documentViewText struct {
	Markdown  string `json:"markdown"`
	Token     string `json:"token"`
	Unsettled bool   `json:"unsettled"`
	Version   *int   `json:"version"`
}

// readViewText is artifactID's text read on p, as the test's login.
func readViewText(t *testing.T, p *dispatchProcess, artifactID string) documentViewText {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", http.StatusOK)
	var text documentViewText
	if err := json.Unmarshal(answer, &text); err != nil || text.Token == "" {
		t.Fatalf("decode the text read of %s: %v: %s", artifactID, err, answer)
	}
	return text
}

// awaitViewText reads artifactID's text read on p until its markdown holds holds, and answers that
// read.
func awaitViewText(t *testing.T, p *dispatchProcess, artifactID, holds string) documentViewText {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the text read of %s to hold %q", artifactID, holds), func() (documentViewText, bool) {
		text := readViewText(t, p, artifactID)
		return text, strings.Contains(text.Markdown, holds)
	})
}

// requireViewToken fails the row unless frame carries the token text answered.
func requireViewToken(t *testing.T, what string, frame documentViewFrame, text documentViewText) {
	t.Helper()
	if frame.Token != text.Token {
		t.Fatalf("%s: %s carries token %s, want the text read's %s (of %q)", what, frame.raw, frame.Token, text.Token, text.Markdown)
	}
}

// editViewDocument replaces was with now in artifactID through writer's API, as the test's login
// with no socket of its own, and answers when the edit was answered and the text read on reader
// once it holds now.
func editViewDocument(t *testing.T, writer, reader *dispatchProcess, artifactID, was, now string) (documentViewText, time.Time) {
	t.Helper()
	writer.call(t, http.MethodPost, editPath(artifactID), editBody(t, was, now, "", false), http.StatusOK)
	committed := time.Now()
	return awaitViewText(t, reader, artifactID, now), committed
}

// checkpointEdit edits the document through B's API, replacing was with now, and requires the
// subscription's next frame to be that edit's: the token A's text read answers after it, and the
// count want. A frame of an earlier step that the row says must not come, such as a count of two
// for one person, would be the next frame instead.
func checkpointEdit(t *testing.T, pair *dispatchPair, view *documentViewSocket, sub, artifactID, was, now string, want int, what string) {
	t.Helper()
	text, committed := editViewDocument(t, pair.b, pair.a, artifactID, was, now)
	frame := view.await(t, sub, committed, documentViewLive, what)
	requireDocumentFrame(t, what, frame)
	requireViewToken(t, what, frame, text)
	requireEditorCount(t, what, frame, want)
}

// ───── editors, followers and their rows ────────────────────────────────────

// openFollower opens login's follower socket on artifactID's room on p, the document socket's URL
// with documentFollowSuffix, and returns once its copy renders want.
func openFollower(t *testing.T, p *dispatchProcess, login, artifactID, want string) *docstest.Peer {
	t.Helper()
	url := strings.Replace(p.documentURL(artifactID), "?", documentFollowSuffix+"?", 1)
	follower := docstest.Dial(t, url, asUser(login), artifactID, crdt.New())
	if err := follower.AwaitText(t, markdown, want); err != nil {
		t.Fatalf("%s's follower socket: %v:\n%s", login, err, p.Output.String())
	}
	return follower
}

// awaitPeerAnswered asks peer's room for its document and waits for the answer. The room answers
// one socket's frames in order, so once it has answered, it has dealt with everything peer sent
// before the ask.
func awaitPeerAnswered(t *testing.T, peer *docstest.Peer, whose string) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-peer.Answers:
		default:
			drained = true
		}
	}
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document through %s: %v", whose, err)
	}
	select {
	case <-peer.Answers:
	case <-peer.Ended:
		t.Fatalf("the room closed %s before it answered its ask", whose)
	case <-time.After(documentViewPatience):
		t.Fatalf("UNKNOWN: the room did not answer %s's ask within %v", whose, documentViewPatience)
	}
}

// requireOpen fails the row when peer's socket has ended.
func requireOpen(t *testing.T, peer *docstest.Peer, whose, when string) {
	t.Helper()
	select {
	case <-peer.Ended:
		t.Fatalf("%s had closed %s", whose, when)
	default:
	}
}

// awaitEditorRowProcesses waits for the document's document_room_editors rows to be those of want
// processes, read through the test's own database handle.
func awaitEditorRowProcesses(t *testing.T, database *store.Store, artifactID string, want int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var processes int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(distinct process) from document_room_editors where artifact_id = $1::uuid`, artifactID).Scan(&processes); err != nil {
			t.Fatalf("read the processes holding editor rows of %s: %v", artifactID, err)
		}
		return processes, processes == want
	})
}

// editorRowsSeen is the newest seen_at of the document's document_room_editors rows, nil while it
// has none.
func editorRowsSeen(t *testing.T, database *store.Store, artifactID string) *time.Time {
	t.Helper()
	var seen *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select max(seen_at) from document_room_editors where artifact_id = $1::uuid`, artifactID).Scan(&seen); err != nil {
		t.Fatalf("read the seen_at of the editor rows of %s: %v", artifactID, err)
	}
	return seen
}

// ───── the rows ─────────────────────────────────────────────────────────────

// Steps (1) to (4) and step (6)'s first half: the reader on A reads a start with the text read's
// token and 0 editors; alice's editing socket on B, opened as cmd/dispatch's editors are
// (openEditorAs, no token), makes it 1 within 2 s; a second socket of hers on B, answered
// read-write once it authenticates, and a third on A keep it 1, and so does closing either; bob's
// socket on A makes it 2, and closing it 1. Three followers - carol's on A, dave's on B, and one of
// alice's own - are counted by nobody: the frame of alice's next keystroke, which both followers
// of others get, still says 1; what carol and dave then type reaches neither alice's copy nor
// either process's text read. Alice's editing socket on B closing, every follower still open, is a
// frame of 0 within 2 s. Each "no frame" is bracketed: the row's next change is the next frame of
// the subscription.
func TestADocumentViewCountsEditorsAcrossProcessesAndNotFollowers(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DVC")
	pair.a.createProject(t, project, "Document view counts")
	_, artifactID := pair.a.createIssueIn(t, project, "Counted editors", "Counted zero.")
	view := openDocumentViews(t, pair.a, "the reader's live socket on A", asUser("reader"))

	start := view.start(t, "doc", artifactID, "step (1)")
	requireViewToken(t, "step (1): the start", start, readViewText(t, pair.a, artifactID))
	requireEditorCount(t, "step (1): the start", start, 0)

	opened := time.Now()
	alice := pair.b.openEditorAs(t, "alice", artifactID, "Counted zero.\n")
	joined := view.await(t, "doc", opened, documentViewLive, "step (2): alice's editing socket on B, opened with no token")
	requireDocumentFrame(t, "step (2)", joined)
	requireEditorCount(t, "step (2)", joined, 1)
	if joined.Token != start.Token {
		t.Fatalf("step (2): alice's editor joining moved the token from %s to %s", start.Token, joined.Token)
	}

	second := pair.b.openEditorAs(t, "alice", artifactID, "Counted zero.\n")
	if scope := authenticateEditor(t, second); scope != "read-write" {
		t.Fatalf("step (3): alice's second editing socket on B was answered %q, want read-write", scope)
	}
	checkpointEdit(t, pair, view, "doc", artifactID, "zero", "one", 1,
		"step (3): an edit with alice's second socket on B open, answered read-write (no frame with 2 before it)")
	third := pair.a.openEditorAs(t, "alice", artifactID, "Counted one.\n")
	if scope := authenticateEditor(t, third); scope != "read-write" {
		t.Fatalf("step (3): alice's editing socket on A was answered %q, want read-write", scope)
	}
	awaitEditorRowProcesses(t, pair.database, artifactID, 2, "editor rows of alice's on both processes")
	checkpointEdit(t, pair, view, "doc", artifactID, "one", "two", 1,
		"step (3): an edit with alice editing on A and on B (one login on two processes is 1)")
	third.Close()
	awaitEditorRowProcesses(t, pair.database, artifactID, 1, "alice's editor row on A to go once her socket there closed")
	checkpointEdit(t, pair, view, "doc", artifactID, "two", "three", 1,
		"step (3): an edit after alice's socket on A closed (no frame with 0 before it)")
	second.Close()
	checkpointEdit(t, pair, view, "doc", artifactID, "three", "four", 1,
		"step (3): an edit after alice's second socket on B closed (no frame with 0 before it)")

	opened = time.Now()
	bob := pair.a.openEditorAs(t, "bob", artifactID, "Counted four.\n")
	both := view.await(t, "doc", opened, documentViewLive, "two logins: bob's editing socket on A beside alice's on B")
	requireDocumentFrame(t, "two logins", both)
	requireEditorCount(t, "two logins", both, 2)
	closed := time.Now()
	bob.Close()
	left := view.await(t, "doc", closed, documentViewLive, "bob's editing socket on A closed")
	requireDocumentFrame(t, "bob left", left)
	requireEditorCount(t, "bob left", left, 1)

	carol := openFollower(t, pair.a, "carol", artifactID, "Counted four.\n")
	if scope, err := carol.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || scope != "readonly" {
		t.Fatalf("step (4): carol's follower socket on A, sending the page's token, was answered %q (%v), want readonly", scope, err)
	}
	dave := openFollower(t, pair.b, "dave", artifactID, "Counted four.\n")
	aliceFollows := openFollower(t, pair.a, "alice", artifactID, "Counted four.\n")
	if err := alice.AwaitText(t, markdown, "Counted four.\n"); err != nil {
		t.Fatalf("alice's editor on B: %v", err)
	}
	typed := time.Now()
	replaceText(t, alice, "Counted four.", "Counted five.")
	for _, follower := range []struct {
		name string
		peer *docstest.Peer
	}{{"carol's follower on A", carol}, {"dave's follower on B", dave}, {"alice's own follower on A", aliceFollows}} {
		if err := follower.peer.AwaitText(t, markdown, "Counted five.\n"); err != nil {
			t.Fatalf("step (4): %s never got alice's edit: %v", follower.name, err)
		}
	}
	text := awaitViewText(t, pair.a, artifactID, "Counted five.")
	typedFrame := view.await(t, "doc", typed, documentViewLive,
		"step (4): alice's keystroke on B with three followers open (no frame above 1 before it)")
	requireDocumentFrame(t, "step (4)", typedFrame)
	requireViewToken(t, "step (4)", typedFrame, text)
	requireEditorCount(t, "step (4): an editor and a follower of one login, and two followers of others", typedFrame, 1)

	replaceText(t, carol, "Counted five.", "Carol followed and typed.")
	awaitPeerAnswered(t, carol, "carol's follower socket on A")
	replaceText(t, dave, "Counted five.", "Dave followed and typed.")
	awaitPeerAnswered(t, dave, "dave's follower socket on B")
	typed = time.Now()
	replaceText(t, alice, "Counted five.", "Counted six.")
	text = awaitViewText(t, pair.a, artifactID, "Counted six.")
	awaitPeerAnswered(t, alice, "alice's editing socket on B")
	for _, read := range []struct{ whose, markdown string }{
		{"A's text read", text.Markdown},
		{"B's text read", awaitViewText(t, pair.b, artifactID, "Counted six.").Markdown},
		{"alice's editor on B", markdown(alice)},
	} {
		if strings.Contains(read.markdown, "followed and typed") {
			t.Fatalf("step (4): what a follower typed reached %s, which holds %q", read.whose, read.markdown)
		}
	}
	afterFollowers := view.await(t, "doc", typed, documentViewLive,
		"step (4): alice's keystroke after the followers' writes (no frame of theirs before it)")
	requireDocumentFrame(t, "step (4)", afterFollowers)
	requireViewToken(t, "step (4)", afterFollowers, text)
	requireEditorCount(t, "step (4)", afterFollowers, 1)

	closed = time.Now()
	alice.Close()
	gone := view.await(t, "doc", closed, documentViewLive, "step (6): alice's editing socket on B closed, the three followers open")
	requireDocumentFrame(t, "step (6)", gone)
	requireEditorCount(t, "step (6)", gone, 0)
	requireOpen(t, carol, "carol's follower on A", "when the count read 0")
	requireOpen(t, dave, "dave's follower on B", "when the count read 0")
	requireOpen(t, aliceFollows, "alice's follower on A", "when the count read 0")
	carol.Close()
	dave.Close()
	aliceFollows.Close()
}

// R1, step (5): with both processes' settlements held off past the row, each keystroke alice types
// in the room on B is a frame on A within 2 s whose token is the token A's and B's text reads
// answer once they hold it, with unsettled true, as the reads say.
func TestADocumentViewFollowsUnsettledTextAcrossProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startSettling(t, nil, documentViewSettle, documentViewSettle)
	project := uniqueProjectKey(t, "DVU")
	pair.a.createProject(t, project, "Document view follows")
	_, artifactID := pair.a.createIssueIn(t, project, "Unsettled text", "Typed zero.")
	view := openDocumentViews(t, pair.a, "the reader's live socket on A", asUser("reader"))

	start := view.start(t, "doc", artifactID, "step (1)")
	requireViewToken(t, "step (1): the start", start, readViewText(t, pair.a, artifactID))
	requireEditorCount(t, "step (1): the start", start, 0)

	opened := time.Now()
	alice := pair.b.openEditorAs(t, "alice", artifactID, "Typed zero.\n")
	joined := view.await(t, "doc", opened, documentViewLive, "alice's editing socket on B")
	requireDocumentFrame(t, "alice joined", joined)
	requireEditorCount(t, "alice joined", joined, 1)

	was := "Typed zero."
	for keystroke, word := range []string{"one", "two", "three"} {
		what := fmt.Sprintf("step (5): keystroke %d, typed in the room on B", keystroke+1)
		now := "Typed " + word + "."
		typed := time.Now()
		replaceText(t, alice, was, now)
		text := awaitViewText(t, pair.a, artifactID, now)
		frame := view.await(t, "doc", typed, documentViewLive, what)
		requireDocumentFrame(t, what, frame)
		requireViewToken(t, what, frame, text)
		if onB := awaitViewText(t, pair.b, artifactID, now); onB.Token != text.Token {
			t.Fatalf("%s: B's text read answers token %s for %q, A's %s", what, onB.Token, onB.Markdown, text.Token)
		}
		if !text.Unsettled || !frame.Unsettled {
			t.Fatalf("%s: the text read says unsettled %t and the frame %s; want both unsettled before any settlement", what, text.Unsettled, frame.raw)
		}
		if !slices.Equal(versionOf(frame.Version), versionOf(text.Version)) {
			t.Fatalf("%s: the frame carries version %v and the text read %v", what, versionOf(frame.Version), versionOf(text.Version))
		}
		requireEditorCount(t, what, frame, 1)
		was = now
	}
}

// versionOf is a version a frame or a text read carries, as a slice that is empty for none.
func versionOf(version *int) []int {
	if version == nil {
		return nil
	}
	return []int{*version}
}

// R1, step (6)'s second half: A drops every notice of the document (its head, the change twin and
// the editors notice) through the test hook while B's API edits it; the frame of the edit reaches
// A's reader within 7 s by the watch's reread, the hook dropped at least one notice, and A's
// listener did not stand its LISTEN again (RoomCounters.ListenStands), so the frame came from the
// reread and not from a reconnect.
func TestADocumentViewRereadsAfterALostNotice(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DVR")
	pair.a.createProject(t, project, "Document view rereads")
	_, artifactID := pair.a.createIssueIn(t, project, "A lost notice", "Reread zero.")
	view := openDocumentViews(t, pair.a, "the reader's live socket on A", asUser("reader"))

	start := view.start(t, "doc", artifactID, "step (1)")
	requireViewToken(t, "step (1): the start", start, readViewText(t, pair.a, artifactID))
	requireEditorCount(t, "step (1): the start", start, 0)

	notices := "/api/v1/artifacts/" + artifactID + "/_test/document-notices"
	stands := documentViewListenStands(t, pair.a, artifactID)
	pair.a.call(t, http.MethodPut, notices, "", http.StatusNoContent)
	released := false
	t.Cleanup(func() {
		if !released {
			_, _ = pair.a.trySend(http.MethodDelete, notices, "", asUser(dispatchTestLogin))
		}
	})
	text, committed := editViewDocument(t, pair.b, pair.a, artifactID, "zero", "one")
	frame := view.await(t, "doc", committed, documentViewRereadBound, "step (6): an edit on B whose every notice A drops")
	requireDocumentFrame(t, "step (6): the reread", frame)
	requireViewToken(t, "step (6): the reread", frame, text)
	requireEditorCount(t, "step (6): the reread", frame, 0)

	var dropped struct {
		Dropped int `json:"dropped"`
	}
	if answer := pair.a.call(t, http.MethodGet, notices, "", http.StatusOK); json.Unmarshal(answer, &dropped) != nil {
		t.Fatalf("decode the dropped notices on A: %s", answer)
	}
	t.Logf("step (6): A dropped %d notices of the document", dropped.Dropped)
	if dropped.Dropped < 1 {
		t.Fatalf("step (6): A's hook dropped no notice of the edit, so the frame may have come from a notice")
	}
	if after := documentViewListenStands(t, pair.a, artifactID); after != stands {
		t.Fatalf("step (6): A's listener stood its LISTEN %d times before the edit and %d after: the frame may have come from a reconnect's read", stands, after)
	}
	pair.a.call(t, http.MethodDelete, notices, "", http.StatusOK)
	released = true
}

// documentViewListenStands is how many times p's document listener has stood its LISTEN since p
// started, as its room counters of artifactID say (GET /api/v1/artifacts/{id}/_test/room-counters).
func documentViewListenStands(t *testing.T, p *dispatchProcess, artifactID string) int64 {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/room-counters", "", http.StatusOK)
	var counters struct {
		ListenStands int64 `json:"listen_stands"`
	}
	if err := json.Unmarshal(answer, &counters); err != nil {
		t.Fatalf("decode the room counters: %v: %s", err, answer)
	}
	return counters.ListenStands
}

// R1, step (7): alice's editing socket on B makes the count 1; once B's presence writer has stamped
// her row again (its seen_at moves, read through the test's own database handle), B is killed with
// SIGKILL and writes nothing more, and the reader on A reads 0 within 30 s.
func TestADocumentViewDropsTheEditorsOfAKilledProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DVK")
	pair.a.createProject(t, project, "Document view drops")
	_, artifactID := pair.a.createIssueIn(t, project, "A killed process", "Killed zero.")
	view := openDocumentViews(t, pair.a, "the reader's live socket on A", asUser("reader"))

	start := view.start(t, "doc", artifactID, "step (1)")
	requireViewToken(t, "step (1): the start", start, readViewText(t, pair.a, artifactID))
	requireEditorCount(t, "step (1): the start", start, 0)

	opened := time.Now()
	pair.b.openEditorAs(t, "alice", artifactID, "Killed zero.\n")
	joined := view.await(t, "doc", opened, documentViewLive, "step (7): alice's editing socket on B")
	requireDocumentFrame(t, "step (7)", joined)
	requireEditorCount(t, "step (7)", joined, 1)

	first := testwait.Until(t, "B's editor row of alice", func() (time.Time, bool) {
		seen := editorRowsSeen(t, pair.database, artifactID)
		if seen == nil {
			return time.Time{}, false
		}
		return *seen, true
	})
	stamped := testwait.Until(t, "B's presence writer to stamp alice's row again", func() (time.Time, bool) {
		seen := editorRowsSeen(t, pair.database, artifactID)
		if seen == nil {
			return time.Time{}, false
		}
		return *seen, seen.After(first)
	})
	t.Logf("step (7): alice's row on B was seen at %s, then stamped at %s", first.Format(time.RFC3339Nano), stamped.Format(time.RFC3339Nano))
	killed := time.Now()
	pair.b.kill(t)
	frame := view.await(t, "doc", killed, documentViewKilledBound, "step (7): B killed with alice's editing socket on it")
	requireDocumentFrame(t, "step (7)", frame)
	requireEditorCount(t, "step (7)", frame, 0)
}

// R1, step (8): the pair runs with a secrets broker (a stub, as TestDispatchReadsItsProofOrigins
// asks one), and a named token of another project is carol's credential. On each process, for an
// id that names no document, an artifact that is not a document, and a document of a private
// project the token does not see, the row reads the text read's answer to that credential and the
// view's: a refusal with the same code and no start or frame of the view, or, where the text read
// answers the document, the view's start with that read's token. A control view on the socket
// then reads the frame of a change, and nothing of a refused view came before it.
func TestADocumentViewOnTwoProcessesAnswersWhatTheTextReadAnswers(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	private, other := uniqueProjectKey(t, "DVP"), uniqueProjectKey(t, "DVO")
	const token = "a-named-token-of-another-project"
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_document_view_refusals",
		Person:       "carol",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{other},
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	pair := startPair(t, map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "dispatch-account-token\n"),
		"DISPATCH_SERVER_URL":                       documentViewServerURL,
	})
	pair.a.createProject(t, other, "The token's project")
	otherIssue, control := pair.a.createIssueIn(t, other, "A readable document", "Readable zero.")
	proof := func(method, path string) http.Header {
		t.Helper()
		signed := caller.Signed(t, method, documentViewServerURL+path, token)
		return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
	}
	textRead := func(p *dispatchProcess, artifactID string) httpAnswer {
		t.Helper()
		path := "/api/v1/artifacts/" + artifactID + "/text"
		return p.send(t, http.MethodGet, path, "", proof(http.MethodGet, path))
	}
	// controlView opens carol's live socket on p and starts its control view: the view of a
	// document of the token's project, whose start carries the token carol's text read answers.
	controlView := func(p *dispatchProcess, what string) *documentViewSocket {
		t.Helper()
		view := openDocumentViews(t, p, "carol's live socket on "+pair.name(p), proof(http.MethodGet, "/ws/live"))
		start := view.start(t, "control", control, what)
		read := textRead(p, control)
		if read.status != http.StatusOK {
			t.Fatalf("%s: carol's text read of the control document answered %s", what, read)
		}
		var text documentViewText
		if err := json.Unmarshal(read.body, &text); err != nil {
			t.Fatalf("%s: decode carol's text read of the control document: %v: %s", what, err, read.body)
		}
		requireViewToken(t, what, start, text)
		return view
	}
	onA := controlView(pair.a, "step (1): carol's control view on A")

	pair.a.createProject(t, private, "A private project")
	_, hidden := pair.a.createIssueIn(t, private, "A private document", "Hidden text.")
	if _, err := pair.database.Pool.Exec(context.Background(),
		`update projects set owner = $2, visibility = 'private' where key = $1`, private, "bob"); err != nil {
		t.Fatalf("make %s bob's private project: %v", private, err)
	}
	file := uploadNotADocument(t, pair.a, otherIssue)
	subjects := []struct{ sub, what, artifactID string }{
		{"missing", "an id that names no document", uuid.NewString()},
		{"file", "an artifact that is not a document", file},
		{"private", "a document of a private project the token does not see", hidden},
	}
	word := "zero"
	for index, p := range []*dispatchProcess{pair.a, pair.b} {
		view := onA
		if p == pair.b {
			view = controlView(p, "step (8): carol's control view on B")
		}
		var refused []string
		for _, subject := range subjects {
			what := fmt.Sprintf("step (8): %s on %s", subject.what, pair.name(p))
			read := textRead(p, subject.artifactID)
			t.Logf("%s: carol's text read answered %s", what, read)
			frame := view.await(t, subject.sub, view.subscribe(t, subject.sub, subject.artifactID), documentViewPatience, what)
			if read.status == http.StatusOK {
				var text documentViewText
				if err := json.Unmarshal(read.body, &text); err != nil {
					t.Fatalf("%s: decode the text read: %v: %s", what, err, read.body)
				}
				if frame.Type != "document_start" {
					t.Fatalf("%s: the text read answers the document, and the view answered %s; want its document_start", what, frame.raw)
				}
				requireViewToken(t, what, frame, text)
				continue
			}
			if frame.Type != "error" || frame.Code != read.code() {
				t.Fatalf("%s: the text read refuses %d %s, and the view answered %s; want its refusal %s", what, read.status, read.code(), frame.raw, read.code())
			}
			refused = append(refused, subject.sub)
		}
		next := []string{"one", "two"}[index]
		text, committed := editViewDocument(t, pair.other(p), p, control, "Readable "+word+".", "Readable "+next+".")
		word = next
		bracket := view.await(t, "control", committed, documentViewLive, "step (8): the control view's frame after the refusals on "+pair.name(p))
		requireDocumentFrame(t, "step (8): the control view", bracket)
		requireViewToken(t, "step (8): the control view", bracket, text)
		for _, frame := range view.read {
			if slices.Contains(refused, frame.Sub) && (frame.Type == "document_start" || frame.Type == "document") {
				t.Errorf("step (8): %s sent %s for a view it refused", view.name, frame.raw)
			}
		}
	}
}

// uploadNotADocument uploads a file that is no document to issue key through p, as the test's
// login, and answers its artifact id.
func uploadNotADocument(t *testing.T, p *dispatchProcess, key string) string {
	t.Helper()
	body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "data.bin"}, "data.bin", "application/octet-stream", []byte("not a document"))
	if err != nil {
		t.Fatal(err)
	}
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", body.String(),
		http.Header{"X-Dispatch-User": {dispatchTestLogin}, "Content-Type": {contentType}})
	var created struct {
		Artifact struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"artifact"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &created) != nil || created.Artifact.ID == "" {
		t.Fatalf("upload a file to %s: %s", key, answer)
	}
	if created.Artifact.Kind == "doc" {
		t.Fatalf("the upload of data.bin to %s made a document: %s", key, answer.body)
	}
	return created.Artifact.ID
}

// R1 (v8), step (9): a server_processes row of an earlier build - room_editors at its default 0,
// its heartbeat fresh, every other column copied from a live process of this pair - inserted
// through the test's own database handle makes the reader on A read editors null within 2 s of
// the insert's commit, and its delete a number within 2 s of the delete's. Such a row whose
// heartbeat is 20 s old, outside the live window, makes no frame of null (the next frame is a
// later edit's, with a number), and its renewal to now() makes one within 2 s.
func TestADocumentViewSaysTheCountIsNotKnownBesideAnEarlierBuildsRow(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DVN")
	pair.a.createProject(t, project, "Document view unknown count")
	_, artifactID := pair.a.createIssueIn(t, project, "An earlier build's row", "Unknown zero.")
	view := openDocumentViews(t, pair.a, "the reader's live socket on A", asUser("reader"))

	start := view.start(t, "doc", artifactID, "step (1)")
	requireViewToken(t, "step (1): the start", start, readViewText(t, pair.a, artifactID))
	requireEditorCount(t, "step (1): the start", start, 0)

	ctx := context.Background()
	earlier := uuid.NewString()
	t.Cleanup(func() {
		_, _ = pair.database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, earlier)
	})
	register := func(age time.Duration) time.Time {
		t.Helper()
		tag, err := pair.database.Pool.Exec(ctx, `
			insert into server_processes (instance, commit, dashboard_build, signing_keys, started_at, heartbeat_at,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake)
			select $1::uuid, commit, dashboard_build, signing_keys, now(), now() - make_interval(secs => $2),
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol, legion_state_intake
			from server_processes where instance <> $1::uuid order by heartbeat_at desc limit 1`, earlier, age.Seconds())
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("step (9): insert an earlier build's row %v old: %v (%d rows)", age, err, tag.RowsAffected())
		}
		return time.Now()
	}
	unregister := func() time.Time {
		t.Helper()
		if tag, err := pair.database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, earlier); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("step (9): delete the earlier build's row: %v (%d rows)", err, tag.RowsAffected())
		}
		return time.Now()
	}

	frame := view.await(t, "doc", register(0), documentViewLive, "step (9): a live row of an earlier build inserted")
	requireDocumentFrame(t, "step (9): the insert", frame)
	requireUnknownEditors(t, "step (9): the insert", frame)
	frame = view.await(t, "doc", unregister(), documentViewLive, "step (9): the earlier build's row deleted")
	requireDocumentFrame(t, "step (9): the delete", frame)
	requireEditorCount(t, "step (9): the delete", frame, 0)

	register(20 * time.Second)
	checkpointEdit(t, pair, view, "doc", artifactID, "zero", "one", 0,
		"step (9): an edit beside an earlier build's row 20 s old, outside the live window (no frame with null before it)")
	tag, err := pair.database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1::uuid`, earlier)
	renewed := time.Now()
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("step (9): renew the earlier build's row: %v (%d rows)", err, tag.RowsAffected())
	}
	frame = view.await(t, "doc", renewed, documentViewLive, "step (9): the earlier build's lapsed row renewed")
	requireDocumentFrame(t, "step (9): the renewal", frame)
	requireUnknownEditors(t, "step (9): the renewal", frame)
}
