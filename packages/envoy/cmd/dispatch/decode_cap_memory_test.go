//go:build memory

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// decodeCap is the most structs ygo decodes in one update, the decode cap a document's live
// state is held to (the docs package's maxUpdateItems).
const decodeCap = 1 << 20

// A person answers an ask in a document whose stored history stands at the decode cap: one more
// struct would leave a state no load decodes. The answer route writes the ask's state into its
// block (KeepAskBlockInStep), and a settlement of the document writes it again (repairAskInStep);
// each would carry the document past the cap. So each leaves the block as it was: the route
// answers 200 and the ask holds the answer, its text reads as before, a browser opens the room
// and syncs, no settlement of the document fails, and the stored state holds the structs and
// clocks it held before. The history is written straight to the database as the fixture: a
// browser's update is the peer hook's to bound, and this drives the server's own writes alone.
func TestAnAnswerToAnAskInADocumentAtTheDecodeCapIsWithheldOverTheAPI(t *testing.T) {
	t.Parallel()
	memory := newMemoryHarness(t)
	writer := memory.start(t)
	issue := writer.createIssue(t, "An answer at the decode cap", "Before.\n\n:::ask{#ask-0 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	askID := writer.blockAsks(t, issue.Key, 1)[0]
	writer.stop(t)
	document := issue.PrimaryArtifactID
	pushStoredHistoryToTheDecodeCap(t, memory, document)
	before := storedState(t, memory, document)

	server := memory.start(t)
	markdown := server.text(t, document)
	words := "Ship it on Friday."
	body, err := json.Marshal(map[string]any{"selected": []string{}, "text": words, "expected_edited_at": nil})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	answered := server.send(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
	if answered.status != http.StatusOK {
		t.Fatalf("the answer was answered %d %.400s, want 200", answered.status, answered.body)
	}
	read := server.send(t, http.MethodGet, "/api/v1/asks/"+askID, "", nil, http.Header{"X-Dispatch-User": {"alice"}})
	var shown struct {
		Ask struct {
			State  string `json:"state"`
			Answer *struct {
				Text *string `json:"text"`
			} `json:"answer"`
		} `json:"ask"`
	}
	ask := &shown.Ask
	if read.status != http.StatusOK || json.Unmarshal(read.body, &shown) != nil || ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != words {
		t.Fatalf("the ask reads %d %.400s, want it answered with %q", read.status, read.body, words)
	}
	memory.waitForSettled(t, document)
	server.loadOverWebsocket(t, document)
	if after := server.text(t, document); after != markdown {
		t.Errorf("the document's text changed after the answer:\n%.400s\nwant as before:\n%.400s", after, markdown)
	}
	output := server.output.String()
	for _, failure := range []string{"dispatch: settle document", "dispatch: a document room failed"} {
		for line := range strings.Lines(output) {
			if strings.Contains(line, failure) && strings.Contains(line, document) {
				t.Errorf("the server logged a settlement failure of the document: %s", line)
			}
		}
	}
	if !strings.Contains(output, "an ask route's write of its block") {
		t.Errorf("the server logged no withheld block write of the ask route: the write reached no decode-cap refusal\n%s", server.outputTail())
	}
	server.stop(t)
	// The settlement every later write of the document arms reconciles the answered ask's block,
	// whose state the route left out: it is settled here, in process, on the stopped server's
	// database, and must leave the stored history as it was and fail nothing.
	logs := &storetest.LockedLog{}
	service := docs.New(docs.Deps{Store: memory.database, Events: events.NewBroker(), Origins: text.NewOrigins(server.base), Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Errorf("settle the answered document: %v", err)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Errorf("shut the settling service down: %v", err)
	}
	if failed := logs.Lines("dispatch: settle document"); failed != "" {
		t.Errorf("the settlement of the answered document failed:\n%s", failed)
	}
	t.Logf("the in-process settlement logged, of withholding answers: %q", logs.Lines("settlement withholds restored answers from their blocks"))
	if after := storedState(t, memory, document); after.structs != before.structs || !reflect.DeepEqual(after.clocks, before.clocks) {
		t.Errorf("the stored state holds %d structs over %v after the answer and its settlement, want the %d over %v it held before", after.structs, after.clocks, before.structs, before.clocks)
	}
}

// pushStoredHistoryToTheDecodeCap appends to document's stored history the characters a browser
// types one at a time at the front of its first paragraph and then deletes, until a load of the
// history holds exactly decodeCap structs: each character stays a struct of its own, since ygo
// merges a struct only into the one on its left whose clock is before it, and a character typed
// at the front has none. The settlement the appends mark owed is taken off, as a browser's edit
// the room took would have been settled.
func pushStoredHistoryToTheDecodeCap(t *testing.T, memory *memoryHarness, document string) {
	t.Helper()
	ctx := context.Background()
	versioned := docs.NewPgVersioned(memory.database)
	loaded, err := versioned.Load(ctx, document)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	browser := crdt.New()
	if err := crdt.ApplyUpdateV1(browser, loaded.Update, nil); err != nil {
		t.Fatalf("decode the stored history: %v", err)
	}
	text := firstParagraphText(t, browser)
	for structs := loadedStructs(t, browser); structs < decodeCap; structs = loadedStructs(t, browser) {
		synced := browser.StateVector()
		typed := decodeCap - structs
		browser.Transact(func(txn *crdt.Transaction) {
			for range typed {
				text.Insert(txn, 0, "x", nil)
			}
		})
		browser.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, typed) })
		if _, err := versioned.AppendUpdate(ctx, document, crdt.EncodeStateAsUpdateV1(browser, synced)); err != nil {
			t.Fatalf("append the typed history: %v", err)
		}
	}
	if structs := loadedStructs(t, browser); structs != decodeCap {
		t.Fatalf("a load of the history holds %d structs, want the %d cap", structs, decodeCap)
	}
	if _, err := memory.database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, document); err != nil {
		t.Fatalf("take off the typed history's settlement marker: %v", err)
	}
}

// loadedStructs is how many structs a load of doc's whole state holds: the state decoded into a
// fresh document, as a room's load decodes the stored history.
func loadedStructs(t *testing.T, doc *crdt.Doc) int {
	t.Helper()
	loaded := crdt.New()
	if err := crdt.ApplyUpdateV1(loaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatalf("decode the document's state: %v", err)
	}
	return loaded.StructCount()
}

// firstParagraphText is the text of the first paragraph of doc's Proof fragment.
func firstParagraphText(t *testing.T, doc *crdt.Doc) *crdt.YXmlText {
	t.Helper()
	for _, block := range doc.GetXmlFragment("prosemirror").Children() {
		paragraph, ok := block.(*crdt.YXmlElement)
		if !ok || paragraph.NodeName != "paragraph" {
			continue
		}
		for _, child := range paragraph.Children() {
			if text, ok := child.(*crdt.YXmlText); ok {
				return text
			}
		}
	}
	t.Fatal("the document holds no paragraph text to type into")
	return nil
}

// stored is what a load of a document's stored history holds: its structs and its clocks.
type stored struct {
	structs int
	clocks  crdt.StateVector
}

// storedState is a load of document's stored history.
func storedState(t *testing.T, memory *memoryHarness, document string) stored {
	t.Helper()
	loaded, err := docs.NewPgVersioned(memory.database).Load(context.Background(), document)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode the stored history: %v", err)
	}
	return stored{structs: doc.StructCount(), clocks: doc.StateVector()}
}
