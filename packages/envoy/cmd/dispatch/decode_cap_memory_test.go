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

// shownAsk is an ask as GET /api/v1/asks/{id} answers it: its state, its answer's text and its
// resolution's kind.
type shownAsk struct {
	State  string `json:"state"`
	Answer *struct {
		Text *string `json:"text"`
	} `json:"answer"`
	Resolution *struct {
		Kind string `json:"kind"`
	} `json:"resolution"`
}

// A person answers an ask in a document whose stored history stands at the decode cap: one more
// struct would leave a state no load decodes. The answer route writes the ask's state into its
// block (KeepAskBlockInStep), and a settlement of the document writes it again (repairAskInStep);
// each would carry the document past the cap, so each leaves the block as it was
// (driveAnAskRouteAtTheDecodeCap).
func TestAnAnswerToAnAskInADocumentAtTheDecodeCapIsWithheldOverTheAPI(t *testing.T) {
	t.Parallel()
	words := "Ship it on Friday."
	driveAnAskRouteAtTheDecodeCap(t, "answer", map[string]any{"selected": []string{}, "text": words, "expected_edited_at": nil}, func(ask shownAsk) bool {
		return ask.State == "answered" && ask.Answer != nil && ask.Answer.Text != nil && *ask.Answer.Text == words
	})
}

// A person resolves an ask in a document whose stored history stands at the decode cap. The resolve
// route writes the resolved state into the ask's block, and a settlement of the document writes it
// again; each would carry the document past the cap, so each leaves the block as it was
// (driveAnAskRouteAtTheDecodeCap).
func TestAResolutionOfAnAskInADocumentAtTheDecodeCapLeavesItsBlockOverTheAPI(t *testing.T) {
	t.Parallel()
	driveAnAskRouteAtTheDecodeCap(t, "resolve", map[string]any{"kind": "resolved", "reason": "Settled in the planning meeting."}, func(ask shownAsk) bool {
		return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == "resolved"
	})
}

// A person declines an ask in a document whose stored history stands at the decode cap. The
// decline route writes the declined state into the ask's block, and a settlement of the document
// writes it again; each would carry the document past the cap, so each leaves the block as it was
// (driveAnAskRouteAtTheDecodeCap).
func TestADeclineOfAnAskInADocumentAtTheDecodeCapLeavesItsBlockOverTheAPI(t *testing.T) {
	t.Parallel()
	driveAnAskRouteAtTheDecodeCap(t, "decline", map[string]any{"note": "Not mine to decide."}, func(ask shownAsk) bool {
		return ask.State == "resolved" && ask.Resolution != nil && ask.Resolution.Kind == "declined"
	})
}

// driveAnAskRouteAtTheDecodeCap sends body to POST /api/v1/asks/{id}/<route> for the ask of a
// document whose stored history stands at the decode cap, and requires: the route answers 200 and
// the ask reads as decided says; the document's text reads as before; a browser opens the room and
// syncs; the server logs the route's withheld block write and no settlement failure of the
// document. The settlement the next write of the document owes it then reconciles the ask's block,
// whose state the route left out: it runs in process on the stopped server's database, and must
// withhold the block's one repair, fail nothing and leave the stored history holding the structs
// and clocks it held before. The history is written straight to the database as the fixture: a
// browser's update is the peer hook's to bound, and this drives the server's own writes alone.
func driveAnAskRouteAtTheDecodeCap(t *testing.T, route string, body map[string]any, decided func(shownAsk) bool) {
	t.Helper()
	memory := newMemoryHarness(t)
	writer := memory.start(t)
	issue := writer.createIssue(t, "An ask to "+route+" at the decode cap", "Before.\n\n:::ask{#ask-0 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	askID := writer.blockAsks(t, issue.Key, 1)[0]
	writer.stop(t)
	document := issue.PrimaryArtifactID
	pushStoredHistoryToTheDecodeCap(t, memory, document)
	before := storedState(t, memory, document)

	server := memory.start(t)
	markdown := server.text(t, document)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s: %v", route, err)
	}
	sent := server.send(t, http.MethodPost, "/api/v1/asks/"+askID+"/"+route, "application/json", bytes.NewReader(encoded), http.Header{"X-Dispatch-User": {"alice"}})
	if sent.status != http.StatusOK {
		t.Fatalf("the %s was answered %d %.400s, want 200", route, sent.status, sent.body)
	}
	read := server.send(t, http.MethodGet, "/api/v1/asks/"+askID, "", nil, http.Header{"X-Dispatch-User": {"alice"}})
	var shown struct {
		Ask shownAsk `json:"ask"`
	}
	if read.status != http.StatusOK || json.Unmarshal(read.body, &shown) != nil || !decided(shown.Ask) {
		t.Fatalf("after the %s the ask reads %d %.400s", route, read.status, read.body)
	}
	memory.waitForSettled(t, document)
	server.loadOverWebsocket(t, document)
	if after := server.text(t, document); after != markdown {
		t.Errorf("the document's text changed after the %s:\n%.400s\nwant as before:\n%.400s", route, after, markdown)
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
	// Any later write of the document marks it owed a settlement, as the route's withheld write
	// did not: it is marked here, and settled in process on the stopped server's database.
	if _, err := memory.database.Pool.Exec(context.Background(), `insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, document); err != nil {
		t.Fatalf("mark the document owed a settlement: %v", err)
	}
	logs := &storetest.LockedLog{}
	service := docs.New(docs.Deps{Store: memory.database, Events: events.NewBroker(), Origins: text.NewOrigins(server.base), Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err := service.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Errorf("settle the document: %v", err)
	}
	if err := service.Shutdown(context.Background()); err != nil {
		t.Errorf("shut the settling service down: %v", err)
	}
	if failed := logs.Lines("dispatch: settle document"); failed != "" {
		t.Errorf("the settlement of the document failed:\n%s", failed)
	}
	if withheld := logs.Lines("settlement withholds its repairs from a document at the decode cap"); !strings.Contains(withheld, "room="+document+" ") || !strings.Contains(withheld, " withheld=1 ") {
		t.Errorf("the settlement of the document logged, of withholding its repairs, %q; want the block's one repair withheld", withheld)
	}
	if after := storedState(t, memory, document); after.structs != before.structs || !reflect.DeepEqual(after.clocks, before.clocks) {
		t.Errorf("the stored state holds %d structs over %v after the %s and its settlement, want the %d over %v it held before", after.structs, after.clocks, route, before.structs, before.clocks)
	}
}

// pushStoredHistoryToTheDecodeCap appends to document's stored history the characters a browser
// types one at a time at the front of its first paragraph and then deletes, until a load of the
// history holds exactly decodeCap structs: each character stays a struct of its own, since ygo
// merges a struct only into the one on its left whose clock is before it, and a character typed
// at the front has none. The appends leave the document owed a settlement, as a browser's edits
// would, which the next server settles.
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
