//go:build !race

// This file holds the HTTP answer to an edit past the decode cap, which the race build does not
// compile: the rebuild runs only past maxUpdateItems, a constant 1 << 20 items, so the history the
// test builds cannot be smaller. envoy-go-race-impossible's step "Test what the race build cannot
// run at all or at full size" runs it at full size (api_norace_test).

package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A document whose stored history stands just under the decode cap takes no edit that carries its
// live state past it while a room of the document is open: the edits route answers 413
// CAP_EXCEEDED, names the way on (close the document in every browser and edit again), and leaves
// the document as it was. Before the rebuild of an edit's history, it refused the same edit
// whether or not a room was open ("this change would leave the document's live state past the
// 1048576 items ygo decodes in one update"), though the text of the document is far below the
// cap: its live state keeps every item its earlier versions deleted. With the room evicted, the
// same edit is taken: the history is rebuilt, and the route answers the edit, its token and its
// version.
func TestAnEditPastTheDecodeCapAnswersOverHTTP(t *testing.T) {
	// Not parallel: the room and the edit's fork each hold a history of a million items.
	handler, database, deps := newTestServer(t, testServerOptions{documentSocket: true, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "Edit past the decode cap", "Spec paragraph.\n")
	artifact := uploadIssueDocument(t, handler, issue.Key, "notes.md", "Seed paragraph.\n")
	const beforeText, afterText = "Editable paragraph.", "Revised paragraph."
	if _, err := docs.NewPgVersioned(database).AppendUpdate(t.Context(), artifact.ID, editHistoryBelowDecodeCap(t, beforeText)); err != nil {
		t.Fatalf("append the history just below the decode cap: %v", err)
	}

	// The room opens when a browser connects: the server loads the document before it upgrades the
	// connection. The browser's one message, a liveness check, is all the server waits for to keep
	// the connection; it asks for no state, so the room sends none of its million items.
	service := deps.Docs.(*docs.Service)
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	const socketID = "edit-decode-cap"
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifact.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	socket, response, err := dialLive(t, gws.DefaultDialer, url, http.Header{
		"X-Dispatch-User": {"alice"},
		socketHeader:      {socketID},
	})
	if err != nil {
		t.Fatalf("open the document's room: response=%v error=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = socket.Close() })
	const messagePing = 9
	ping := encoding.EncodeBytes(func(message *encoding.Encoder) {
		message.WriteVarString(artifact.ID)
		message.WriteVarUint(messagePing)
	})
	if err := socket.WriteMessage(gws.BinaryMessage, ping); err != nil {
		t.Fatalf("send the room a liveness check: %v", err)
	}

	path := "/api/v1/artifacts/" + artifact.ID
	read := func() artifactText {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path+"/text", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the document: status=%d body=%.400s", response.Code, response.Body.String())
		}
		return decodeBody[artifactText](t, response)
	}
	before := read()
	if !strings.Contains(before.Markdown, beforeText) || before.Token == "" {
		t.Fatalf("the document reads %.200q with token %q, want %q and a token", before.Markdown, before.Token, beforeText)
	}

	// The replacement adds more items than one earlier version did, which is more than the margin
	// the history leaves under the cap.
	body := map[string]any{"ops": []model.EditOp{{
		Op: "replace", Find: beforeText, With: afterText + "\n\n" + strings.Repeat("z\n\n", 8192),
	}}}
	refused := dispatchRequest(t, handler, http.MethodPost, path+"/edits", body, "alice")
	if refused.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("edit with the room open: status=%d body=%.400s, want 413", refused.Code, refused.Body.String())
	}
	refusal := decodeBody[map[string]string](t, refused)
	const closeThenEdit = "Close it in every browser, then edit again after two minutes"
	if len(refusal) != 2 || refusal["code"] != "CAP_EXCEEDED" || !strings.Contains(refusal["error"], closeThenEdit) {
		t.Fatalf("edit with the room open: body=%s, want only code CAP_EXCEEDED and an error naming %q", refused.Body.String(), closeThenEdit)
	}
	if still := read(); still.Markdown != before.Markdown || still.Token != before.Token {
		t.Fatalf("the refused edit left the document reading %.200q with token %q, want it as it was, with token %q", still.Markdown, still.Token, before.Token)
	}

	// The browser leaves, and the server evicts the room it left behind.
	if err := socket.Close(); err != nil {
		t.Fatalf("close the browser's connection: %v", err)
	}
	testwait.Receive(t, "the document server to let go of the closed connection", sockets.done(socketID))
	if err := service.Evict(t.Context(), artifact.ID); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}

	accepted := dispatchRequest(t, handler, http.MethodPost, path+"/edits", body, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("edit with no room open: status=%d body=%.400s, want 200", accepted.Code, accepted.Body.String())
	}
	edit := decodeBody[editArtifactResponse](t, accepted)
	if edit.Applied != 1 || !edit.Changed || len(edit.LostOps) != 0 || len(edit.UnchangedOps) != 0 || edit.Token == "" || edit.Version == nil || !strings.Contains(edit.Written, afterText) {
		t.Fatalf("edit with no room open: body=%.2400s, want one applied edit, no lost or unchanged operation, a token, a version, and %q in written", accepted.Body.String(), afterText)
	}
	if after := read(); !strings.Contains(after.Markdown, afterText) || strings.Contains(after.Markdown, beforeText) || after.Token == before.Token {
		t.Fatalf("after the edit the document reads %.200q with token %q, want %q in place of %q and a token other than %q", after.Markdown, after.Token, afterText, beforeText, before.Token)
	}
}

// editHistoryBelowDecodeCap is the history of a document that was rewritten as whole versions, as
// uploads write them, until the next version would pass the decode cap (docs.MaxUpdateItems): each
// version keeps the first two paragraphs and writes 4,096 others, and the live state keeps every
// item the versions before it deleted. It is one update of one client, as compaction folds such
// rows, with a margin left under the cap that is less than what one more version adds. docs'
// tests build the same history (historyBelowDecodeCap), which this package cannot import.
func editHistoryBelowDecodeCap(t *testing.T, editable string) []byte {
	t.Helper()
	const margin = 64
	capItems := uint64(docs.MaxUpdateItems())
	writer := crdt.New(crdt.WithClientID(7))
	fragment := writer.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	write := func(index int) {
		t.Helper()
		markdown := "Kept paragraph.\n\n" + editable + "\n\n" + strings.Repeat(string('a'+rune(index%26))+"\n\n", 4096)
		next, err := pmdoc.ParseForWrite(markdown, tree)
		if err != nil {
			t.Fatalf("parse version %d: %v", index+1, err)
		}
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, next) }); err != nil {
			t.Fatalf("write version %d: %v", index+1, err)
		}
		tree = next
	}
	items := func(update []byte) uint64 {
		t.Helper()
		count, ok := docs.UpdateItems(update)
		if !ok {
			t.Fatal("the history names more than one client")
		}
		return count
	}
	write(0)
	first := items(crdt.EncodeStateAsUpdateV1(writer, nil))
	write(1)
	added := items(crdt.EncodeStateAsUpdateV1(writer, nil)) - first
	versions := 1 + int((capItems-margin-first)/added)
	for index := 2; index < versions; index++ {
		write(index)
	}
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	if count := items(stored); count > capItems-margin || count+added <= capItems-margin {
		t.Fatalf("%d versions left %d items, %d each, want the history within one version of %d items", versions, count, added, capItems-margin)
	}
	return stored
}
