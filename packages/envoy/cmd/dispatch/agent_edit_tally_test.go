package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// `envoy-dispatch agent-edit-share --tally` reads the `dispatch: agent edit` lines of the serving
// pods on stdin, keeps of each only its `path` and its `whole_causes`, and prints what
// `c-production` counts (dispatch://INFRA-7453, the plan's section 18 and section 15's H13): the
// agent edits, the edits by `path`, the edits by each cause of a whole render - an edit whose
// line names two causes counted once under each - and the share with the cause `verbatim text`,
// whose denominator counts each edit once. It opens no database and prints nothing else:
//
//	agent-edit-share: agent edits=<n>
//	agent-edit-share: path warm=<n> cold=<n>
//	agent-edit-share: cause "<cause>" edits=<n>
//	agent-edit-share: share cause "verbatim text"=<n to two decimals>
//
// One `cause` line per cause the lines hold, in the order the causes first appear, and the share
// is the edits whose causes hold `verbatim text` over the agent edits.
//
// The lines are the server's own: the edits run through the API's edits route in this process,
// against a test database, and the lines are read from the logger the server writes them to, in
// the slog text form a pod's log holds. The first edit of each document is cold, since no room
// of this process holds it; the second is warm, since a browser's socket holds the room open
// across it, as the agent edit benchmarks of docs and api hold a room for their warm rows. A
// cold write loads no room of its own and no settlement runs between the two edits, so without
// that reader both edits would fork the store cold. The document holding an inline `html` node
// makes its cold edit render whole twice over, for its load and for the text the renderer writes
// as it stands, so that line names two causes, `load,verbatim text`.
func TestTheAgentEditTallyCountsEachPathAndCause(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's
	// that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault), and a run points
	// the process's own stdin at the lines the command reads.
	var written logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&written, nil))
	ctx := context.Background()
	database := storetest.Open(t)
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	// The document socket the room's reader dials, which api.Register mounts for a document
	// service that serves one (api/server.go, `/ws/doc/{room}`).
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	seedEditCostIssue(t, ctx, database)

	shapes := editCostDocuments()
	// A document of plain text, whose warm edit renders no whole document, and one holding an
	// inline `html` node, whose every edit renders whole with the cause `verbatim text`.
	for _, name := range []string{"plain", "html"} {
		document := shapes[name]
		id, _ := seedEditCostDocument(t, ctx, database, document)
		first, second := "the first edit of "+name, "the second edit of "+name
		path := "/api/v1/artifacts/" + id + "/edits"
		edit := func(find, with string) {
			t.Helper()
			status, _, _ := editThroughTheRoute(t, router, path, map[string]any{
				"op": "replace", "find": find, "with": with,
			})
			if status != http.StatusOK {
				t.Logf("the edit replacing %q in the %s document answered %d", find, name, status)
			}
		}
		edit(document.marker, first)
		reader := holdEditCostRoom(t, server.URL, id)
		edit(first, second)
		reader.Close()
	}

	lines := written.Lines(`msg="dispatch: agent edit"`)
	code, out := runAgentEditShare(t, nil, lines, "--tally")
	// The first assertion: the subcommand's exit status. The base knows no `agent-edit-share`
	// and answers 2 with its unknown-subcommand message, and its server writes no `dispatch:
	// agent edit` line for the tally to read.
	if code != 0 {
		failAsExpectedAtBase(t, editCostCheck, "TestTheAgentEditTallyCountsEachPathAndCause/the tally's exit status",
			"the tally over %d lines exited %d, want 0:\n%s\n%s", strings.Count(lines, "\n"), code, lines, out)
	}
	for _, want := range []string{
		"agent-edit-share: agent edits=4",
		"agent-edit-share: path warm=2 cold=2",
		// The cold edits' loads, and the two edits of the document holding the inline `html`
		// node; the cold one of those names both causes and is counted under each.
		"agent-edit-share: cause \"load\" edits=2",
		"agent-edit-share: cause \"verbatim text\" edits=2",
		// Two of the four edits, each counted once in the denominator.
		"agent-edit-share: share cause \"verbatim text\"=0.50",
	} {
		requireOutputLine(t, out, want)
	}
}

// editCostRoomWait bounds each wait on the room a reader holds open: a room that takes longer
// than this to load or to answer is stuck rather than slow.
const editCostRoomWait = 2 * time.Minute

// holdEditCostRoom opens the document's room and keeps it resident, so the edit that follows is
// a warm one: a browser's socket, as the agent edit benchmarks of docs and api hold a room for
// their warm rows, dialled in this process since nothing here is measured. It returns once the
// room has answered with the document, which is when the room stands; the caller closes the peer
// after its warm edit.
func holdEditCostRoom(t *testing.T, serverURL, artifactID string) *docstest.Peer {
	t.Helper()
	// The document socket admits a caller by their sign-in cookie alone (api/server.go), the
	// one signedIn puts on a request of this package's router.
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", 0, testSigningKey, true))
	if err != nil {
		t.Fatalf("issue the reader's session cookie: %v", err)
	}
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(serverURL, "http")+"/ws/doc/"+artifactID,
		http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}}, artifactID, crdt.New())
	if _, err := peer.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), editCostRoomWait); err != nil {
		peer.Close()
		t.Fatalf("the room did not admit the reader holding it open: %v", err)
	}
	select {
	case <-peer.Answers:
	case <-peer.Ended:
		t.Fatal("the room closed the reader's socket before it answered with the document")
	case <-time.After(editCostRoomWait):
		peer.Close()
		t.Fatalf("the room did not answer the reader with the document within %s", editCostRoomWait)
	}
	return peer
}
