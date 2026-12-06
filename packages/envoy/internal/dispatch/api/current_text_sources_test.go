package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sourceTextAnswer struct {
	Markdown string          `json:"markdown"`
	Token    string          `json:"token"`
	Tree     *sourceTextNode `json:"markdown_tree"`
}

type sourceTextNode struct {
	Type    string           `json:"type"`
	Attrs   pmdoc.Attrs      `json:"attrs,omitempty"`
	Text    string           `json:"text,omitempty"`
	Marks   []sourceTextMark `json:"marks,omitempty"`
	Content []sourceTextNode `json:"content,omitempty"`
}

type sourceTextMark struct {
	Type  string      `json:"type"`
	Attrs pmdoc.Attrs `json:"attrs"`
}

// readSourceText is GET /api/v1/artifacts/{id}/text as alice. Where trees, it reads the tree as a
// reader of its marks does (`Dispatch-Trees: 1` and `Dispatch-Marks: 1`); where asks, it reads the
// asks member (`Dispatch-Asks: 1`).
func readSourceText(t *testing.T, handler http.Handler, artifactID string, trees, asks bool) sourceTextAnswer {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/text"
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
		request.Header.Set(contracts.DispatchMarksHeader, "1")
	}
	if asks {
		request.Header.Set("Dispatch-Asks", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s (trees %t, asks %t): status=%d body=%s", path, trees, asks, response.Code, response.Body.String())
	}
	answer := decodeBody[sourceTextAnswer](t, response)
	if trees && answer.Tree == nil {
		t.Fatalf("GET %s gave no markdown_tree: %s", path, response.Body.String())
	}
	return answer
}

func sourceNodeIDs(tree *sourceTextNode) []string {
	ids := make([]string, len(tree.Content))
	for i, block := range tree.Content {
		ids[i], _ = block.Attrs[pmdoc.BlockIDAttr].(string)
	}
	return ids
}

func requireSourceIDs(t *testing.T, tree *sourceTextNode, want []string) {
	t.Helper()
	if got := sourceNodeIDs(tree); !slices.Equal(got, want) {
		t.Errorf("served top-level IDs = %q, want %q", got, want)
	}
	for i, node := range tree.Content {
		if i < len(want) && want[i] == "" {
			if value, present := node.Attrs[pmdoc.BlockIDAttr]; present {
				t.Errorf("unproved child %d carries blockId=%v, want no blockId key", i, value)
			}
		}
	}
}

func requireSourceMarks(t *testing.T, tree *sourceTextNode, want map[string]string) {
	t.Helper()
	got := make(map[string]string)
	var walk func(sourceTextNode)
	walk = func(node sourceTextNode) {
		for _, mark := range node.Marks {
			switch docs.MarkKind(mark.Type) {
			case docs.MarkComment, docs.MarkSuggestion, docs.MarkAsk:
				id, _ := mark.Attrs["id"].(string)
				if _, expected := want[id]; expected && mark.Type != string(docs.MarkComment) {
					t.Errorf("served mark %q has type %q, want %s", id, mark.Type, docs.MarkComment)
				}
				got[id] += node.Text
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(*tree)
	for id, text := range want {
		if got[id] != text {
			t.Errorf("served mark %q covers %q, want %q", id, got[id], text)
		}
	}
	for id, text := range got {
		if _, ok := want[id]; !ok {
			t.Errorf("unexpected served mark %q over %q", id, text)
		}
	}
}

func settledSourceWork(t *testing.T, documents *docs.Service) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the document service to finish appends and settlements", func() (error, bool) {
		err := documents.IdleForTest(ctx)
		return err, err == nil
	})
}

func sourceComment(t *testing.T, handler http.Handler, issueKey, artifactID, quote string) model.Anchor {
	t.Helper()
	comment := createThreadComment(t, handler, issueKey, map[string]any{
		"body": "Comment on " + quote, "anchor": map[string]any{"artifact": artifactID, "quote": quote},
	}, "alice")
	if comment.Anchor == nil || comment.Anchor.BlockID == nil || comment.Anchor.MarkID == "" {
		t.Fatalf("new comment did not anchor by block and mark: %#v", comment.Anchor)
	}
	return *comment.Anchor
}

func sourceNamedVersion(t *testing.T, handler http.Handler, artifactID string) model.Version {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions", map[string]string{"summary": "Version with live sources"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("name version: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Version](t, response)
}

func sourceLiveIDs(t *testing.T, peer *syncedPeer) []string {
	t.Helper()
	peer.barrier(t)
	tree, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser's live tree: %v", err)
	}
	ids := make([]string, len(tree.Children))
	for i, child := range tree.Children {
		ids[i], _ = child.Attrs[pmdoc.BlockIDAttr].(string)
		if ids[i] == "" {
			t.Fatalf("live child %d (%s) has no block ID", i, child.Type)
		}
	}
	return ids
}

func sourceVersionRow(t *testing.T, database *store.Store, id string, number int) (markdown string, token *string, record, tree, displaySources bool) {
	t.Helper()
	err := database.Pool.QueryRow(t.Context(), `
		select v.markdown, v.document_token,
		       exists(select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.number = v.number and octet_length(s.sources) > 0),
		       exists(select 1 from text_trees t where t.sum = sha256(convert_to(v.markdown, 'UTF8')) and t.mode = $3 and t.version = $4),
		       exists(select 1 from text_tree_sources s where s.sum = sha256(convert_to(v.markdown, 'UTF8')) and s.mode = $3 and s.version = $4 and octet_length(s.sources) > 0)
		from artifact_versions v where v.artifact_id = $1 and v.number = $2
	`, id, number, int16(pmdoc.DisplayLatest), pmdoc.DisplayTreeVersionNow()).Scan(&markdown, &token, &record, &tree, &displaySources)
	if err != nil {
		t.Fatalf("read version %d's stamp and source rows: %v", number, err)
	}
	return
}

func requireStoredSourceRows(t *testing.T, database *store.Store, id string, number int, wantRecord bool) (string, *string) {
	t.Helper()
	markdown, token, record, tree, display := sourceVersionRow(t, database, id, number)
	if record != wantRecord || tree != true || display != true || (token != nil) != wantRecord {
		t.Errorf("version %d rows: stamped=%t artifact_version_sources=%t text_trees=%t text_tree_sources=%t; want %t, %t, true, true", number, token != nil, record, tree, display, wantRecord, wantRecord)
	}
	return markdown, token
}

func dropSourceRecord(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `delete from artifact_version_sources where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("delete live record: %v", err)
	}
}

type sourceReadWork struct {
	rendered func() []string
}

func watchSourceReadWork(t *testing.T) sourceReadWork {
	t.Helper()
	rendered, stop := docs.WatchDocumentRendersForTest()
	t.Cleanup(stop)
	return sourceReadWork{rendered}
}

func (w sourceReadWork) read(t *testing.T, label string, handler http.Handler, artifactID string, renders int, builds uint64) sourceTextAnswer {
	t.Helper()
	beforeRenders, beforeBuilds := len(w.rendered()), pmdoc.DisplayTreeBuilds()
	answer := readSourceText(t, handler, artifactID, true, false)
	if got := len(w.rendered()) - beforeRenders; got != renders {
		t.Errorf("%s: document renders = %d, want %d", label, got, renders)
	}
	if got := pmdoc.DisplayTreeBuilds() - beforeBuilds; got != builds {
		t.Errorf("%s: display builds = %d, want %d", label, got, builds)
	}
	return answer
}

// sourceDocumentServer is a server whose document service settles nothing during a test: its
// settle delay, xidFixtureSettlesNothing, is past every -timeout this package runs under, so no
// settlement a write arms is work settledSourceWork waits for (docs.Service.IdleForTest counts a
// settlement armed to fire before the test binary's deadline). An hour was not past them: under
// the race legs' -timeout 70m, a row that ran in the binary's first minutes, as a row that is not
// parallel does, waited out the hour of the settlement its named version armed before it read.
func sourceDocumentServer(t *testing.T, logger *slog.Logger) (http.Handler, *store.Store, *docs.Service) {
	t.Helper()
	var documents *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: xidFixtureSettlesNothing, TestHooks: true, Logger: logger})
		shutDownAtEnd(t, documents)
		return documents
	})
	return handler, database, documents
}

const sourceReadQuote = "sandpiper on the shore"

func settledMarkedSources(t *testing.T, handler http.Handler, documents *docs.Service) (id string, version int, ids []string, anchor model.Anchor) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", "Document source records", "Context.")
	artifact := createIssueDocument(t, handler, issue.Key, "shore.md", unshownText("A "+sourceReadQuote+" stops to drink.")+"\n")
	anchor = sourceComment(t, handler, issue.Key, artifact.ID, sourceReadQuote)
	v := sourceNamedVersion(t, handler, artifact.ID)
	peer := connectBrowserPeer(t, documents, artifact.ID)
	settledSourceWork(t, documents)
	return artifact.ID, v.Number, sourceLiveIDs(t, peer), anchor
}

func TestASettledResidentDocumentsTextReadRendersAndParsesNothing(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	handler, database, documents := sourceDocumentServer(t, nil)
	id, version, ids, anchor := settledMarkedSources(t, handler, documents)
	markdown, _ := requireStoredSourceRows(t, database, id, version, true)
	read := watchSourceReadWork(t).read(t, "settled read", handler, id, 0, 0)
	if read.Markdown != markdown {
		t.Errorf("settled read answered %q, want stored markdown %q", read.Markdown, markdown)
	}
	requireSourceIDs(t, read.Tree, ids)
	requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
}

func TestASettledResidentReadWithNoVersionRecordRendersOnceThenNever(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	handler, database, documents := sourceDocumentServer(t, nil)
	id, version, ids, anchor := settledMarkedSources(t, handler, documents)
	requireStoredSourceRows(t, database, id, version, true)
	// Keep docs/replica.go's weak load rendering alive until the other server's first read.
	old := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(old) })
	other, otherDocuments := newerBuildDocuments(t, database, xidFixtureSettlesNothing)
	connectBrowserPeer(t, otherDocuments, id)
	settledSourceWork(t, otherDocuments)
	dropSourceRecord(t, database, id)
	watch := watchSourceReadWork(t)
	first := watch.read(t, "first read with the record deleted", handler, id, 1, 0)
	requireStoredSourceRows(t, database, id, version, true)
	second := watch.read(t, "second read immediately after the first", handler, id, 0, 0)
	remote := watch.read(t, "read on another server of the same database", other, id, 0, 0)
	for _, read := range []sourceTextAnswer{first, second, remote} {
		requireSourceIDs(t, read.Tree, ids)
		requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
	}
}

func TestASettledResidentReadServesALongTypedBlockIDAsWritten(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Length-prefixed IDs", "Context.")
	long := strings.Repeat("aZ9-", 50)
	artifact := createIssueDocument(t, handler, issue.Key, "typed-id.md", fmt.Sprintf(":::plan_task{#%s steps=\"implementer\"}\nCheck the shore.\n:::\n\n%s\n", long, unshownText("A regular paragraph.")))
	peer := connectBrowserPeer(t, documents, artifact.ID)
	settledSourceWork(t, documents)
	ids := sourceLiveIDs(t, peer)
	if len(ids) != 2 || ids[0] != long || len(ids[1]) != 36 {
		t.Fatalf("live IDs = %q, want the long typed ID and a paragraph UUID", ids)
	}
	requireStoredSourceRows(t, database, artifact.ID, 1, true)
	read := watchSourceReadWork(t).read(t, "settled read of long ID", handler, artifact.ID, 0, 0)
	requireSourceIDs(t, read.Tree, ids)
}

func TestAFirstTextReadOfANewlyStoredDocumentParsesNoMarkdown(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	handler, database, documents := sourceDocumentServer(t, nil)
	id, version, ids, anchor := settledMarkedSources(t, handler, documents)
	requireStoredSourceRows(t, database, id, version, true)
	if err := documents.Evict(t.Context(), id); err != nil {
		t.Fatalf("evict the settled document: %v", err)
	}
	settledSourceWork(t, documents)
	other, otherDocuments := newerBuildDocuments(t, database, xidFixtureSettlesNothing)
	if slices.Contains(documents.ResidentRooms(), id) || slices.Contains(otherDocuments.ResidentRooms(), id) {
		t.Fatal("a server has a room for the cold document")
	}
	watch := watchSourceReadWork(t)
	for _, read := range []sourceTextAnswer{
		watch.read(t, "first cold read", handler, id, 1, 0),
		watch.read(t, "cached cold read", handler, id, 0, 0),
		watch.read(t, "first cold read on a second server", other, id, 1, 0),
	} {
		requireSourceIDs(t, read.Tree, ids)
		requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
	}
}

func TestATreeStoredWithNoSourcesIsParsedOnceThenNever(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	handler, database, documents := sourceDocumentServer(t, nil)
	id, version, ids, anchor := settledMarkedSources(t, handler, documents)
	markdown, _ := requireStoredSourceRows(t, database, id, version, true)
	key := texttrees.Key{Sum: pmdoc.TextSum(markdown), Mode: pmdoc.DisplayLatest}
	other, otherDocuments := newerBuildDocuments(t, database, xidFixtureSettlesNothing)
	connectBrowserPeer(t, otherDocuments, id)
	settledSourceWork(t, otherDocuments)
	if _, err := database.Pool.Exec(t.Context(), `delete from text_tree_sources where sum = $1 and mode = $2 and version = $3`, key.Sum[:], int16(key.Mode), pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("delete only the display sources: %v", err)
	}
	watch := watchSourceReadWork(t)
	first := watch.read(t, "first read without display sources", handler, id, 0, 1)
	// A second server in this process can hit pmdoc's shared caches, so inspect the database at
	// the response boundary as well: a server in another process must not need that cache.
	stored, err := texttrees.For(database).ReadSourceKeys(t.Context(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read backfilled display sources: %v", err)
	}
	if sources, ok := pmdoc.ReadDisplaySources(stored[key]); !ok || len(sources.Blocks) == 0 {
		t.Errorf("first response left no decodable display sources in the database")
	}
	second := watch.read(t, "second server read immediately after the first response", other, id, 0, 0)
	third := watch.read(t, "later read on the first server", handler, id, 0, 0)
	for _, read := range []sourceTextAnswer{first, second, third} {
		requireSourceIDs(t, read.Tree, ids)
		requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
	}
}

// answeredSourceAsk is kept resident throughout the rows that compare its two Markdown forms.
func answeredSourceAsk(t *testing.T, handler http.Handler, documents *docs.Service, askFirst bool) (string, int, []string, model.Anchor) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", "An answered ask and a mark", "Context.")
	const question = "Ship the source record?"
	ask := ":::ask{#ship-sources urgency=\"med\" multiple=\"false\"}\n" + question + "\n\n- Ship: Now.\n- Hold: Later.\n:::\n"
	paragraph := unshownText("A "+sourceReadQuote+" returns in spring.") + "\n"
	markdown := paragraph + "\n" + ask
	if askFirst {
		markdown = ask + "\n" + paragraph
	}
	artifact := createIssueDocument(t, handler, issue.Key, "source-ask.md", markdown)
	peer := connectBrowserPeer(t, documents, artifact.ID)
	documents.SettleNow(artifact.ID)
	askID := indexedDecisionBlocks(t, handler, issue.Key, artifact.ID, map[string]string{"ship-sources": question})["ship-sources"]
	anchor := sourceComment(t, handler, issue.Key, artifact.ID, sourceReadQuote)
	answerDecisionBlock(t, handler, askID, "alice", []string{"Ship"}, "Ship it.", nil)
	version := sourceNamedVersion(t, handler, artifact.ID)
	settledSourceWork(t, documents)
	return artifact.ID, version.Number, sourceLiveIDs(t, peer), anchor
}

func TestAMarkAfterAnAnsweredAskLandsInBothAskForms(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	id, version, ids, anchor := answeredSourceAsk(t, handler, documents, true)
	markdown, _ := requireStoredSourceRows(t, database, id, version, true)
	kept := readSourceText(t, handler, id, true, false)
	stripped := readSourceText(t, handler, id, true, true)
	keptOpener, keptBody, _ := strings.Cut(kept.Markdown, "\n")
	strippedOpener, strippedBody, _ := strings.Cut(stripped.Markdown, "\n")
	if kept.Markdown != markdown || keptOpener == strippedOpener || keptBody != strippedBody || !strings.Contains(keptOpener, `state="answered"`) {
		t.Errorf("want the stored form and a form differing only at the answered ask's opening line; kept=%q stripped=%q stored=%q", kept.Markdown, stripped.Markdown, markdown)
	}
	for _, read := range []sourceTextAnswer{kept, stripped} {
		requireSourceIDs(t, read.Tree, ids)
		requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
	}
}

func TestAnUnloadableHistoryServesOnlyProvedIDsAndMarks(t *testing.T) {
	// Not parallel: it changes a document service test hook from the API package.
	logs := &storetest.LockedLog{}
	handler, database, documents := sourceDocumentServer(t, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	id, version, ids, anchor := answeredSourceAsk(t, handler, documents, false)
	markdown, _ := requireStoredSourceRows(t, database, id, version, true)
	fallbacks, err := documents.UnloadDocumentReadsForTest(id)
	if err != nil {
		t.Fatalf("arm unloadable history: %v", err)
	}
	for _, row := range []struct {
		name          string
		asks, missing bool
	}{
		{"byte-identical read with record", false, false},
		{"stripped read with record", true, false},
		{"byte-identical read without record", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.missing {
				dropSourceRecord(t, database, id)
			}
			beforeFallbacks := fallbacks()
			beforeLog := len(logs.String())
			read := readSourceText(t, handler, id, true, row.asks)
			if got := fallbacks() - beforeFallbacks; got != 1 {
				t.Errorf("stored-markdown fallbacks = %d, want 1", got)
			}
			if identical := read.Markdown == markdown; identical == row.asks {
				t.Errorf("read markdown is byte-identical to version: %t, want %t", identical, !row.asks)
			}
			proved := !row.asks && !row.missing
			if proved {
				requireSourceIDs(t, read.Tree, ids)
				requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: sourceReadQuote})
			} else {
				requireSourceIDs(t, read.Tree, []string{"", "ship-sources"})
				requireSourceMarks(t, read.Tree, nil)
			}
			warnings := 0
			for line := range strings.Lines(logs.String()[beforeLog:]) {
				if strings.Contains(line, "level=WARN") && strings.Contains(line, id) {
					warnings++
				}
			}
			wantWarnings := 1
			if proved {
				wantWarnings = 0
			}
			if warnings != wantWarnings {
				t.Errorf("warnings naming the artifact = %d, want %d", warnings, wantWarnings)
			}
		})
	}
}

func TestASettledReadPairsFromItsStoredRecordAsAFreshReadDoes(t *testing.T) {
	// Not parallel: the render and display build counters are process-wide.
	logs := captureLog(t)
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Pairing proof on stored reads", "Context.")
	quotes := []string{"first tern", "middle stilt", "last heron"}
	artifact := createIssueDocument(t, handler, issue.Key, "three-blocks.md", unshownText(quotes[0])+"\n\n:::plan_task{#middle steps=\"implementer\"}\n"+quotes[1]+"\n:::\n\n"+quotes[2]+"\n")
	anchors := make([]model.Anchor, len(quotes))
	for i, quote := range quotes {
		anchors[i] = sourceComment(t, handler, issue.Key, artifact.ID, quote)
	}
	version := sourceNamedVersion(t, handler, artifact.ID)
	ids := sourceLiveIDs(t, connectBrowserPeer(t, documents, artifact.ID))
	settledSourceWork(t, documents)
	markdown, _ := requireStoredSourceRows(t, database, artifact.ID, version.Number, true)

	// The persisted display input represents a display reader that drew the middle directive as
	// literal Markdown. Keeping its byte range but no character sources makes its type and its
	// anchor independently unprovable. The surrounding paragraphs keep the real source readings.
	encoded, sources, _ := pmdoc.DisplayTreeWithSourcesToStore(pmdoc.TextSum(markdown), markdown, pmdoc.DisplayLatest)
	var tree sourceTextNode
	if err := json.Unmarshal(encoded, &tree); err != nil || len(tree.Content) != 3 || len(sources.Blocks) != 3 || len(sources.Textblocks) != 3 {
		t.Fatalf("fixture needs three display blocks and three textblocks: tree=%s blocks=%v textblocks=%d error=%v", encoded, sources.Blocks, len(sources.Textblocks), err)
	}
	middle := sources.Blocks[1]
	tree.Content[1] = sourceTextNode{Type: "paragraph", Content: []sourceTextNode{{Type: "text", Text: markdown[middle.From:middle.To]}}}
	sources.Textblocks[1] = nil
	literal, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	key := texttrees.Key{Sum: pmdoc.TextSum(markdown), Mode: pmdoc.DisplayLatest}
	if _, err := database.Pool.Exec(t.Context(), `delete from text_tree_sources where sum=$1 and mode=$2 and version=$3`, key.Sum[:], int16(key.Mode), pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update text_trees set tree=$4 where sum=$1 and mode=$2 and version=$3`, key.Sum[:], int16(key.Mode), pmdoc.DisplayTreeVersionNow(), literal); err != nil {
		t.Fatal(err)
	}
	if err := texttrees.For(database).StoreModeSources(t.Context(), []texttrees.ModeSources{{Key: key, Sources: pmdoc.AppendDisplaySources(nil, sources)}}); err != nil {
		t.Fatal(err)
	}
	other, _ := newerBuildDocuments(t, database, xidFixtureSettlesNothing)
	watch := watchSourceReadWork(t)
	wantIDs := []string{ids[0], "", ids[2]}
	wantMarks := map[string]string{anchors[0].MarkID: quotes[0], anchors[2].MarkID: quotes[2]}
	for _, read := range []sourceTextAnswer{
		watch.read(t, "resident with a stored live record", handler, artifact.ID, 0, 0),
		watch.read(t, "cold with a freshly rendered live record", other, artifact.ID, 1, 0),
	} {
		if len(read.Tree.Content) != 3 || read.Tree.Content[1].Type != "paragraph" || len(read.Tree.Content[1].Content) != 1 || !strings.Contains(read.Tree.Content[1].Content[0].Text, ":::plan_task") {
			t.Errorf("the middle block did not draw as literal Markdown: %#v", read.Tree.Content)
		}
		requireSourceIDs(t, read.Tree, wantIDs)
		requireSourceMarks(t, read.Tree, wantMarks)
	}
	if log := logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, artifact.ID) || !strings.Contains(log, anchors[1].MarkID) {
		t.Errorf("the unpairable middle mark was not logged at WARN with the artifact and mark IDs")
	}
}
