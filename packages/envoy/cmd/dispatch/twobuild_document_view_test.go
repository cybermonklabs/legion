//go:build twobuild

package main

// The quoted comment, the follower socket, the document view and its editor count beside the
// previous build (check d-contract steps 3, 4 and 6; plan section 4.1's rows marked TB). Each row
// starts the previous build's process first and reads which kind of build it is from the
// room_editors value it registers in server_processes while its row is the registry's only one
// (besidePairingOf), as twobuild_owner_lock_test.go reads owner_lock_protocol (ownerLockPairingOf),
// never from a job's name, a variable or a commit: 0, the column's default, for a build before this
// one, which reports no editors and serves none of the three, as dispatch-two-builds pairs this tree
// with main; 1 for this tree's own build, as dispatch-two-builds-same pairs it. Each row asserts its
// pairing's case: beside a build at 0, 404 NO_ROUTE on both quoted routes with nothing written, no
// upgrade on the follow route with no socket of the document held there, INVALID_FRAME for the view,
// and editors null on this build's view until that process has stopped, then a number; beside a
// build at 1, 201 with the mark on the quoted block, a follower admitted readonly and not counted, a
// document_start with a number, and a number throughout.
//
// The rows reach the server through the wire and the harness main already has, so the file
// compiles in a tree of main. In the pod they skip, as every row of this suite does without
// DISPATCH_PREVIOUS_BUILD (openBuild).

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

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ───── which previous build ─────────────────────────────────────────────────

// besidePairing is the case the rows run, by the room_editors the previous build registers
// (besidePairingOf).
type besidePairing int

const (
	// besideEarlierBuild is a previous build at room_editors 0: it reports no editors, so while it
	// is live this build's views count none, and it serves no quoted comment, no follower socket
	// and no document view.
	besideEarlierBuild besidePairing = iota + 1
	// besideSameBuild is a previous build at room_editors 1, this tree's: it serves all three as
	// this build does.
	besideSameBuild
)

func (p besidePairing) String() string {
	switch p {
	case besideEarlierBuild:
		return "a build that reports no editors (room_editors 0)"
	case besideSameBuild:
		return "a build that reports its editors (room_editors 1)"
	}
	return fmt.Sprintf("besidePairing(%d)", int(p))
}

// besidePairingOf is the pairing of a previous build that registers roomEditors. No row states a
// case for any other value, so for one it answers an error, which fails the row rather than
// skipping it.
func besidePairingOf(roomEditors int) (besidePairing, error) {
	switch roomEditors {
	case 0:
		return besideEarlierBuild, nil
	case 1:
		return besideSameBuild, nil
	}
	return 0, fmt.Errorf("the previous build registers room_editors %d, and the document view rows state a case only for 0, a build that reports no editors, and 1, this tree's", roomEditors)
}

// registeredRoomEditors waits up to within for the one server process database's registry holds
// and answers the room_editors it registered with. process is that process and name what a failure
// calls it. The read polls, since a build may serve a moment before its registration commits. It
// fails the test when the registry holds more than one process, when process exits before its row
// reads, or when within passes first.
func registeredRoomEditors(t *testing.T, database *store.Store, process *dispatchProcess, name string, within time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		rows, err := database.Pool.Query(context.Background(), `select room_editors::int from server_processes`)
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("read the registered server processes: %v", err)
		}
		switch {
		case len(values) == 1:
			return values[0]
		case len(values) > 1:
			t.Fatalf("the registry holds %d server processes, at room_editors %v, where the %s's should be its only one", len(values), values, name)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %s registered no server process within %s:\n%s", name, within, process.Output.String())
		}
		select {
		case <-process.Exited:
			t.Fatalf("the %s exited before it registered:\n%s", name, process.Output.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// startBesideBuilds starts the previous build's process, reads its pairing from the room_editors
// it registers while its row is the registry's only one, and then starts this tree's process
// beside it.
func startBesideBuilds(t *testing.T) (*twoBuilds, besidePairing) {
	t.Helper()
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	pairing, err := besidePairingOf(registeredRoomEditors(t, builds.database, previous, builds.previousName(), 30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the %s is %s", builds.previousName(), pairing)
	builds.startCurrent(t, nil)
	return builds, pairing
}

// ───── the live socket and the text read ────────────────────────────────────

const (
	// besideLive is the bound on a frame while the processes are healthy (R1).
	besideLive = 2 * time.Second
	// besidePatience is how long a read the check sets no bound on waits.
	besidePatience = 30 * time.Second
)

// besideFrame is one frame a live socket sent, decoded into the members of a document view's frames
// and of a refusal, and when the socket's reader took it.
type besideFrame struct {
	Type    string          `json:"type"`
	Sub     string          `json:"sub"`
	Token   string          `json:"token"`
	Editors json.RawMessage `json:"editors"`
	Code    string          `json:"code"`

	raw string
	at  time.Time
}

// editors is the frame's editor count, and whether it is known.
func (f besideFrame) editors() (int, bool) {
	var count *int
	if err := json.Unmarshal(f.Editors, &count); err != nil || count == nil {
		return 0, false
	}
	return *count, true
}

// besideView is a live socket a row subscribes document views on: every frame it is sent arrives
// on frames, in order, until the socket ends.
type besideView struct {
	name   string
	conn   *gws.Conn
	frames chan besideFrame
	ended  chan struct{}
	err    error
}

// openBesideView opens p's live socket as the test's login and reads it until the test ends.
func openBesideView(t *testing.T, p *dispatchProcess, name string) *besideView {
	t.Helper()
	conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(p.port)+"/ws/live", asUser(dispatchTestLogin))
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open %s: %v (%s)", name, err, status)
	}
	view := &besideView{name: name, conn: conn, frames: make(chan besideFrame, 256), ended: make(chan struct{})}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = conn.Close()
	})
	go func() {
		defer close(view.ended)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				view.err = err
				return
			}
			frame := besideFrame{raw: string(data), at: time.Now()}
			_ = json.Unmarshal(data, &frame)
			select {
			case view.frames <- frame:
			case <-done:
				return
			}
		}
	}()
	return view
}

// subscribe sends a subscribe of sub to artifactID's document view and answers when it was sent.
func (v *besideView) subscribe(t *testing.T, sub, artifactID string) time.Time {
	t.Helper()
	sent := time.Now()
	if err := v.conn.WriteJSON(map[string]any{"type": "subscribe", "sub": sub,
		"view": map[string]string{"kind": "document", "artifact_id": artifactID}}); err != nil {
		t.Fatalf("subscribe %s on %s: %v", sub, v.name, err)
	}
	return sent
}

// await takes the socket's frames until the next one of sub, logging each, and answers it. It must
// come within bound of since; none within besidePatience, or the socket ending first, observed
// nothing (UNKNOWN).
func (v *besideView) await(t *testing.T, sub string, since time.Time, bound time.Duration, what string) besideFrame {
	t.Helper()
	patience := max(bound, besidePatience)
	giveUp := time.NewTimer(time.Until(since.Add(patience)))
	defer giveUp.Stop()
	for {
		var frame besideFrame
		select {
		case frame = <-v.frames:
		case <-v.ended:
			select {
			case frame = <-v.frames:
			default:
				t.Fatalf("%s: UNKNOWN: %s ended (%v) before it sent a frame of %s", what, v.name, v.err, sub)
			}
		case <-giveUp.C:
			t.Fatalf("%s: UNKNOWN: %s sent no frame of %s within %v", what, v.name, sub, patience)
		}
		t.Logf("%s read %s", v.name, frame.raw)
		if frame.Sub != sub || frame.Type == "heartbeat" {
			continue
		}
		took := frame.at.Sub(since).Round(time.Millisecond)
		t.Logf("%s: the frame of %s came %v after the change", what, sub, took)
		if took > bound {
			t.Fatalf("%s: %s read %s %v after the change, past the %v bound", what, v.name, frame.raw, took, bound)
		}
		return frame
	}
}

// start subscribes sub to artifactID's document view and requires its document_start.
func (v *besideView) start(t *testing.T, sub, artifactID, what string) besideFrame {
	t.Helper()
	frame := v.await(t, sub, v.subscribe(t, sub, artifactID), besidePatience, what)
	if frame.Type != "document_start" {
		t.Fatalf("%s: %s answered the document view of %s with %s, want its document_start", what, v.name, artifactID, frame.raw)
	}
	return frame
}

// requireBesideCount fails the row unless frame counts want editors.
func requireBesideCount(t *testing.T, what string, frame besideFrame, want int) {
	t.Helper()
	if count, known := frame.editors(); !known || count != want {
		t.Fatalf("%s: %s carries editors %s, want %d", what, frame.raw, frame.Editors, want)
	}
}

// requireBesideUnknown fails the row unless frame says its count is not known: editors null.
func requireBesideUnknown(t *testing.T, what string, frame besideFrame) {
	t.Helper()
	if _, known := frame.editors(); known || string(frame.Editors) != "null" {
		t.Fatalf("%s: %s carries editors %s, want null", what, frame.raw, frame.Editors)
	}
}

// besideTreeNode is a node of the text read's markdown_tree, as the rows read it.
type besideTreeNode struct {
	Type    string           `json:"type"`
	Attrs   map[string]any   `json:"attrs"`
	Text    string           `json:"text"`
	Marks   []besideTreeMark `json:"marks"`
	Content []besideTreeNode `json:"content"`
}

// besideTreeMark is a mark of a text node of the markdown_tree.
type besideTreeMark struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
}

// besideText is what the text read answers that the rows read.
type besideText struct {
	Markdown string         `json:"markdown"`
	Token    string         `json:"token"`
	Tree     besideTreeNode `json:"markdown_tree"`
}

// readBesideText is artifactID's text read on p, as the test's login, with the served tree
// (Dispatch-Trees: 1).
func readBesideText(t *testing.T, p *dispatchProcess, artifactID string) besideText {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/text"
	answer := p.send(t, http.MethodGet, path, "", http.Header{"X-Dispatch-User": {dispatchTestLogin}, "Dispatch-Trees": {"1"}})
	var text besideText
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &text) != nil || text.Token == "" {
		t.Fatalf("GET %s: %s", path, answer)
	}
	return text
}

// besideEdit replaces was with now in artifactID through p's API, as the test's login, and answers
// when the edit was answered and p's text read once it holds now.
func besideEdit(t *testing.T, p *dispatchProcess, artifactID, was, now string) (besideText, time.Time) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		jsonBody(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": was, "with": now}}}), http.StatusOK)
	committed := time.Now()
	return testwait.Until(t, fmt.Sprintf("the text read of %s to hold %q", artifactID, now), func() (besideText, bool) {
		text := readBesideText(t, p, artifactID)
		return text, strings.Contains(text.Markdown, now)
	}), committed
}

// besideTextOf is every character of node's text nodes, in order.
func besideTextOf(node besideTreeNode) string {
	var text strings.Builder
	text.WriteString(node.Text)
	for _, child := range node.Content {
		text.WriteString(besideTextOf(child))
	}
	return text.String()
}

// besideBlockHolding is the top-level block of tree whose text holds quote, and its id, which the
// served tree names (attrs.blockId); it fails the row unless exactly one block holds it and has an
// id.
func besideBlockHolding(t *testing.T, tree besideTreeNode, quote string) (besideTreeNode, string) {
	t.Helper()
	var holding []besideTreeNode
	for _, block := range tree.Content {
		if strings.Contains(besideTextOf(block), quote) {
			holding = append(holding, block)
		}
	}
	if len(holding) != 1 {
		t.Fatalf("the served tree holds %q in %d top-level blocks, want one: %+v", quote, len(holding), tree)
	}
	id, _ := holding[0].Attrs["blockId"].(string)
	if id == "" {
		t.Fatalf("the served tree's block holding %q carries no blockId: %+v", quote, holding[0])
	}
	return holding[0], id
}

// besideMarkedText is the text of node's text nodes that carry the comment mark of id, in order.
func besideMarkedText(node besideTreeNode, id string) string {
	var text strings.Builder
	for _, mark := range node.Marks {
		if mark.Type == "proofComment" && mark.Attrs["id"] == id {
			text.WriteString(node.Text)
			break
		}
	}
	for _, child := range node.Content {
		text.WriteString(besideMarkedText(child, id))
	}
	return text.String()
}

// besideComments is how many comments name artifactID in their anchor, read through the test's own
// database handle.
func besideComments(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where anchor->>'artifact_id' = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the comments on %s: %v", artifactID, err)
	}
	return count
}

// besideFollowURL is artifactID's follower socket on p: the document socket's URL with /follow
// after its path and the same query (contracts.DocumentFollowSocketSuffix, written out so the file
// compiles in a tree of main).
func besideFollowURL(p *dispatchProcess, artifactID string) string {
	return strings.Replace(p.documentURL(artifactID), "?", "/follow?", 1)
}

// besideResidentRooms lists the documents p holds a room of now (GET /api/v1/artifacts/_test/rooms).
func besideResidentRooms(t *testing.T, p *dispatchProcess) []string {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/_test/rooms", "", http.StatusOK)
	var listed struct {
		Rooms []string `json:"rooms"`
	}
	if err := json.Unmarshal(answer, &listed); err != nil {
		t.Fatalf("decode the resident rooms: %v: %s", err, answer)
	}
	return listed.Rooms
}

// ───── the rows ─────────────────────────────────────────────────────────────

// besideQuote is the quoted words of the quoted comment row, and besideQuoted the one paragraph of
// its documents that holds them.
const (
	besideQuote  = "hit"
	besideQuoted = "left hit right"
)

// d-contract step (3): a quoted comment, read from this build's text read, posted to the previous
// build's process on each quoted route - an issue's document through the issue's route, a project's
// document through the document's route. Beside a build at 0 each answers 404 NO_ROUTE and writes no
// comment and no mark (the token stands); beside a build at 1 each answers 201 with its mark on the
// quoted words of the quoted block, as this build's served tree shows it.
func TestAQuotedCommentBesideThePreviousBuild(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds, pairing := startBesideBuilds(t)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "QTB")
	current.createProject(t, project, "Quoted beside the previous build")
	key, issueDocument := current.createIssueIn(t, project, "Quoted on the issue's route", besideQuoted)
	uploaded := current.call(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		jsonBody(t, map[string]string{"name": "quoted.md", "content": besideQuoted + "\n"}), http.StatusCreated)
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded, &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("decode the project document's upload: %v: %s", err, uploaded)
	}
	projectDocument := created.Artifact.ID

	for _, route := range []struct{ name, path, artifact, artifactID string }{
		{"the issue's route", "/api/v2/issues/" + key + "/quoted-comments", "spec", issueDocument},
		{"the document's route", "/api/v2/artifacts/" + projectDocument + "/quoted-comments", projectDocument, projectDocument},
	} {
		t.Run(route.name, func(t *testing.T) {
			read := readBesideText(t, current, route.artifactID)
			_, block := besideBlockHolding(t, read.Tree, besideQuote)
			before := besideComments(t, builds.database, route.artifactID)
			posted := previous.send(t, http.MethodPost, route.path, jsonBody(t, map[string]any{
				"body": "Quoted beside the previous build",
				"quoted": map[string]any{"artifact": route.artifact, "quote": besideQuote, "token": read.Token,
					"place": map[string]string{"first_block": block, "last_block": block, "prefix": "left ", "suffix": " right"}},
			}), asUser(dispatchTestLogin))
			t.Logf("the %s answered POST %s with %s", builds.previousName(), route.path, posted)
			switch pairing {
			case besideEarlierBuild:
				if posted.status != http.StatusNotFound || posted.code() != "NO_ROUTE" {
					t.Errorf("the %s answered POST %s with %s, want 404 NO_ROUTE", builds.previousName(), route.path, posted)
				}
				if after := besideComments(t, builds.database, route.artifactID); after != before {
					t.Errorf("the refused quoted comment wrote %d comments on the document", after-before)
				}
				if after := readBesideText(t, current, route.artifactID); after.Token != read.Token {
					t.Errorf("the refused quoted comment moved the document's token from %s to %s", read.Token, after.Token)
				}
			case besideSameBuild:
				if posted.status != http.StatusCreated {
					t.Fatalf("the %s answered POST %s with %s, want 201", builds.previousName(), route.path, posted)
				}
				var comment struct {
					Anchor struct {
						BlockID *string `json:"block_id"`
						MarkID  string  `json:"mark_id"`
					} `json:"anchor"`
				}
				if err := json.Unmarshal(posted.body, &comment); err != nil || comment.Anchor.MarkID == "" ||
					comment.Anchor.BlockID == nil || *comment.Anchor.BlockID != block {
					t.Fatalf("the quoted comment's anchor is %s, want a mark on block %s", posted.body, block)
				}
				marked := readBesideText(t, current, route.artifactID)
				holding, _ := besideBlockHolding(t, marked.Tree, besideQuote)
				if words := besideMarkedText(holding, comment.Anchor.MarkID); words != besideQuote {
					t.Fatalf("the quoted block carries mark %s over %q, want over %q: %+v", comment.Anchor.MarkID, words, besideQuote, holding)
				}
			}
		})
	}
}

// d-contract step (4): a follower socket sent to the previous build's process. Beside a build at 0
// it is not upgraded, and that process holds no room of the document; beside a build at 1 it is
// admitted, answered readonly to the page's token, gets this build's edit, and this build's view
// counts it nowhere: the frame of that edit says 0.
func TestAFollowerSocketBesideThePreviousBuild(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds, pairing := startBesideBuilds(t)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "FTB")
	current.createProject(t, project, "Followed beside the previous build")
	_, artifactID := current.createIssueIn(t, project, "Followed on the previous build", "Followed zero.")
	switch pairing {
	case besideEarlierBuild:
		conn, response, err := gws.DefaultDialer.Dial(besideFollowURL(previous, artifactID), asUser("carol"))
		if err == nil {
			_ = conn.Close()
			t.Fatalf("the %s upgraded a follower socket of %s", builds.previousName(), artifactID)
		}
		if response == nil {
			t.Fatalf("UNKNOWN: the %s answered no response to a follower socket: %v", builds.previousName(), err)
		}
		t.Logf("the %s answered a follower socket %s", builds.previousName(), response.Status)
		if response.StatusCode == http.StatusSwitchingProtocols {
			t.Fatalf("the %s answered a follower socket 101", builds.previousName())
		}
		if rooms := besideResidentRooms(t, previous); slices.Contains(rooms, artifactID) {
			t.Fatalf("the %s holds a room of %s after it refused the follower socket: %v", builds.previousName(), artifactID, rooms)
		}
	case besideSameBuild:
		view := openBesideView(t, current, "a live socket on the current build")
		requireBesideCount(t, "the start", view.start(t, "doc", artifactID, "the view on the current build"), 0)
		follower := docstest.Dial(t, besideFollowURL(previous, artifactID), asUser("carol"), artifactID, crdt.New())
		if scope, err := follower.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || scope != "readonly" {
			t.Fatalf("carol's follower socket on the %s, sending the page's token, was answered %q (%v), want readonly", builds.previousName(), scope, err)
		}
		if err := follower.AwaitText(t, markdown, "Followed zero.\n"); err != nil {
			t.Fatalf("carol's follower socket on the %s: %v", builds.previousName(), err)
		}
		text, committed := besideEdit(t, current, artifactID, "zero", "one")
		frame := view.await(t, "doc", committed, besideLive, "an edit on the current build with carol following on the previous build")
		if frame.Type != "document" || frame.Token != text.Token {
			t.Fatalf("the frame of the edit is %s, want a document frame with the text read's token %s", frame.raw, text.Token)
		}
		requireBesideCount(t, "the frame of the edit, carol following", frame, 0)
		if err := follower.AwaitText(t, markdown, "Followed one.\n"); err != nil {
			t.Fatalf("carol's follower socket on the %s never got the edit: %v", builds.previousName(), err)
		}
	}
}

// d-contract step (4), beside it: a document view subscribed on the previous build's process.
// Beside a build at 0 it is refused INVALID_FRAME; beside a build at 1 it is answered a
// document_start with a number.
func TestTheDocumentViewBesideThePreviousBuild(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds, pairing := startBesideBuilds(t)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "VTB")
	current.createProject(t, project, "Viewed beside the previous build")
	_, artifactID := current.createIssueIn(t, project, "Viewed on the previous build", "Viewed text.")
	view := openBesideView(t, previous, "a live socket on the "+builds.previousName())
	frame := view.await(t, "doc", view.subscribe(t, "doc", artifactID), besidePatience, "the view on the "+builds.previousName())
	switch pairing {
	case besideEarlierBuild:
		if frame.Type != "error" || frame.Code != "INVALID_FRAME" {
			t.Fatalf("the %s answered the document view with %s, want INVALID_FRAME", builds.previousName(), frame.raw)
		}
	case besideSameBuild:
		if frame.Type != "document_start" {
			t.Fatalf("the %s answered the document view with %s, want its document_start", builds.previousName(), frame.raw)
		}
		if _, known := frame.editors(); !known {
			t.Fatalf("the %s's document_start carries editors %s, want a number", builds.previousName(), frame.Editors)
		}
	}
}

// d-contract step (6): a document view on this build's process while the previous build's process
// is live, then once it has stopped. Beside a build at 0 the start and the frame of an edit say
// editors null, and the previous build's stop is a frame with a number; beside a build at 1 every
// frame carries a number, the frame of an edit after that stop among them.
func TestTheEditorCountBesideThePreviousBuild(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds, pairing := startBesideBuilds(t)
	previous, current := builds.previous(), builds.current()
	project := uniqueProjectKey(t, "ETB")
	current.createProject(t, project, "Counted beside the previous build")
	_, artifactID := current.createIssueIn(t, project, "Counted beside the previous build", "Counted zero.")
	view := openBesideView(t, current, "a live socket on the current build")
	start := view.start(t, "doc", artifactID, "the view on the current build")
	switch pairing {
	case besideEarlierBuild:
		requireBesideUnknown(t, "the start, the "+builds.previousName()+" live", start)
		text, committed := besideEdit(t, current, artifactID, "zero", "one")
		frame := view.await(t, "doc", committed, besideLive, "an edit, the "+builds.previousName()+" live")
		if frame.Type != "document" || frame.Token != text.Token {
			t.Fatalf("the frame of the edit is %s, want a document frame with the text read's token %s", frame.raw, text.Token)
		}
		requireBesideUnknown(t, "the frame of an edit, the "+builds.previousName()+" live", frame)
		stopping := time.Now()
		stop(t, previous)
		t.Logf("the %s stopped %v after its SIGTERM", builds.previousName(), time.Since(stopping).Round(time.Millisecond))
		frame = view.await(t, "doc", stopping, besidePatience, "the "+builds.previousName()+" stopped")
		if frame.Type != "document" {
			t.Fatalf("the frame of the stop is %s, want a document frame", frame.raw)
		}
		requireBesideCount(t, "the frame of the "+builds.previousName()+"'s stop", frame, 0)
	case besideSameBuild:
		requireBesideCount(t, "the start, the "+builds.previousName()+" live", start, 0)
		stop(t, previous)
		text, committed := besideEdit(t, current, artifactID, "zero", "one")
		frame := view.await(t, "doc", committed, besideLive, "an edit after the "+builds.previousName()+" stopped")
		if frame.Type != "document" || frame.Token != text.Token {
			t.Fatalf("the frame of the edit is %s, want a document frame with the text read's token %s, and no frame before it", frame.raw, text.Token)
		}
		requireBesideCount(t, "the frame of an edit after the "+builds.previousName()+" stopped", frame, 0)
	}
}
