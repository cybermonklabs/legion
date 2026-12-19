package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	currentCell      = "red knot"
	currentTable     = "| Bird | Place |\n| --- | --- |\n| " + currentCell + " | sandbar |\n"
	currentTwinWords = "on the shore"
)

var currentMarkAuthor = model.Actor{Kind: "user", ID: "alice"}

type drawnAnchor struct {
	kind docs.MarkKind
	text string
}

func currentAnchorMarks(tree *sourceTextNode) map[string]drawnAnchor {
	found := make(map[string]drawnAnchor)
	var visit func(*sourceTextNode)
	visit = func(node *sourceTextNode) {
		for _, mark := range node.Marks {
			kind := docs.MarkKind(mark.Type)
			switch kind {
			case docs.MarkComment, docs.MarkSuggestion, docs.MarkAsk:
				id, _ := mark.Attrs["id"].(string)
				found[id] = drawnAnchor{kind, found[id].text + node.Text}
			}
		}
		for i := range node.Content {
			visit(&node.Content[i])
		}
	}
	visit(tree)
	return found
}

// requireCurrentMark checks every text run that carries the mark, as well as their joined text.
// A nil expected attribute means the key must be absent, not present with null.
func requireCurrentMark(t *testing.T, node *sourceTextNode, id string, want drawnAnchor, attrs map[string]any) {
	t.Helper()
	if got := currentAnchorMarks(node)[id]; got != want {
		t.Errorf("served mark %q = {%s %q}, want {%s %q}", id, got.kind, got.text, want.kind, want.text)
	}
	var visit func(*sourceTextNode)
	visit = func(node *sourceTextNode) {
		for _, mark := range node.Marks {
			if mark.Attrs["id"] != id {
				continue
			}
			if mark.Type != string(want.kind) {
				t.Errorf("served mark %q over %q has type %q, want %q", id, node.Text, mark.Type, want.kind)
			}
			for key, expected := range attrs {
				got, present := mark.Attrs[key]
				if present != (expected != nil) || got != expected {
					t.Errorf("served mark %q attribute %s = %v (present: %t), want %v (present: %t)", id, key, got, present, expected, expected != nil)
				}
			}
		}
		for i := range node.Content {
			visit(&node.Content[i])
		}
	}
	visit(node)
}

func currentComment(t *testing.T, handler http.Handler, issue, artifact string, anchor map[string]any, replacement *string) model.Comment {
	t.Helper()
	anchor["artifact"] = artifact
	input := map[string]any{"anchor": anchor, "body": "Please review these words."}
	if replacement != nil {
		input["suggestion"] = map[string]string{"replace_with": *replacement}
	}
	comment := createThreadComment(t, handler, issue, input, "alice")
	if comment.Anchor == nil || comment.Anchor.MarkID == "" {
		t.Fatalf("comment %s has no mark: %#v", comment.ID, comment.Anchor)
	}
	return comment
}

func currentAnchoredAsk(t *testing.T, handler http.Handler, issue, artifact, quote string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Why here?", "anchor": map[string]any{"artifact": artifact, "quote": quote},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create anchored ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := decodeBody[model.Ask](t, response)
	if ask.Anchor == nil || ask.Anchor.MarkID == "" {
		t.Fatalf("ask %s has no anchor mark: %#v", ask.ID, ask.Anchor)
	}
	return ask.Anchor.MarkID
}

func currentBrowserMark(kind docs.MarkKind, id, suggestionKind string) pmdoc.Mark {
	by := pmdoc.Some(docs.ActorRef(currentMarkAuthor))
	if kind == docs.MarkSuggestion {
		var named pmdoc.Attr[string]
		if suggestionKind != "" {
			named = pmdoc.Some(suggestionKind)
		}
		return pmdoc.Mark{Type: string(kind), Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some(id), By: by, Kind: named}}}
	}
	return pmdoc.Mark{Type: string(kind), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(id), By: by}}}
}

// currentTextRequest is a GET of a route that serves a document's current text, as alice, with its
// tree (`Dispatch-Trees: 1`) and, where marks, with the anchor marks on that tree
// (`Dispatch-Marks: 1`, contracts.DispatchMarksHeader).
func currentTextRequest(t *testing.T, handler http.Handler, target string, marks bool) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(displayTreesHeader, "1")
	if marks {
		request.Header.Set(contracts.DispatchMarksHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s (marks=%t): status=%d body=%s", target, marks, response.Code, response.Body.String())
	}
	return response
}

func TestTheTextReadsTreeMarksACommentOnTheSecondOfTwoEqualPhrases(t *testing.T) {
	t.Parallel()
	handler, _, _ := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Comment on the second phrase", "First "+currentTwinWords+".\n\nSecond "+currentTwinWords+".\n")
	comment := currentComment(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]any{"quote": currentTwinWords, "occurrence": 1}, nil)
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	if len(read.Tree.Content) != 2 {
		t.Fatalf("served %d paragraphs, want 2", len(read.Tree.Content))
	}
	requireSourceMarks(t, &read.Tree.Content[0], nil)
	requireSourceMarks(t, &read.Tree.Content[1], map[string]string{comment.Anchor.MarkID: currentTwinWords})
}

func TestTheTextReadsTreeMarksACommentInATableCell(t *testing.T) {
	t.Parallel()
	handler, _, _ := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Comment inside a table cell", currentTable)
	anchor := sourceComment(t, handler, issue.Key, issue.PrimaryArtifactID, currentCell)
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	table := read.Tree.Content[0]
	if table.Type != "table" || len(table.Content) != 2 || len(table.Content[1].Content) != 2 {
		t.Fatalf("served tree does not hold the two-column table: %#v", table)
	}
	requireSourceMarks(t, &table.Content[1].Content[0], map[string]string{anchor.MarkID: currentCell})
	requireSourceMarks(t, read.Tree, map[string]string{anchor.MarkID: currentCell})
}

func TestTheTextReadsTreeMarksASuggestion(t *testing.T) {
	t.Parallel()
	handler, _, _ := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Suggestion on one phrase", "A red knot stops to feed.")
	comment := currentComment(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]any{"quote": currentCell}, new("sanderling"))
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	requireCurrentMark(t, read.Tree, comment.Anchor.MarkID, drawnAnchor{docs.MarkSuggestion, currentCell}, map[string]any{"kind": "replace", "by": "user:alice"})
}

func TestTheTextReadsTreeMarksAnAnchoredAsk(t *testing.T) {
	t.Parallel()
	handler, database, _ := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Question about one phrase", "A red knot stops to feed.")
	id := currentAnchoredAsk(t, handler, issue.Key, issue.PrimaryArtifactID, currentCell)
	if _, found := findMarkProjection(t, database, issue.PrimaryArtifactID, id); found {
		t.Fatalf("anchored ask %s unexpectedly has a margin record", id)
	}
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	requireCurrentMark(t, read.Tree, id, drawnAnchor{docs.MarkAsk, currentCell}, map[string]any{"by": "user:alice", "createdAt": nil})
}

func TestTheTextReadsTreeMarksWordsWrittenWithAnEscape(t *testing.T) {
	t.Parallel()
	handler, _, _ := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Literal punctuation in a comment", `\*\*not bold\*\* and \[not link]\(x) and snake_case`)
	want := make(map[string]string)
	for _, quote := range []string{"**not", "[not", "case"} {
		anchor := sourceComment(t, handler, issue.Key, issue.PrimaryArtifactID, quote)
		want[anchor.MarkID] = quote
	}
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	for _, spelling := range []string{`\*\*not bold\*\*`, `\[not link]\(x)`, "snake_case"} {
		if !strings.Contains(read.Markdown, spelling) {
			t.Errorf("served markdown %q does not contain literal spelling %q", read.Markdown, spelling)
		}
	}
	requireSourceMarks(t, read.Tree, want)
}

// peerCurrentComment applies one mark as the browser does, then records it through the API.
func peerCurrentComment(t *testing.T, handler http.Handler, peer *syncedPeer, issue string, change func(*pmdoc.Node, pmdoc.Mark)) model.Comment {
	t.Helper()
	id := uuid.NewString()
	peer.edit(t, func(tree *pmdoc.Node) error {
		change(tree, currentBrowserMark(docs.MarkComment, id, ""))
		return nil
	})
	peer.barrier(t)
	return currentComment(t, handler, issue, peer.artifactID, map[string]any{"mark_id": id}, nil)
}

func TestTheTextReadsTreeMarksWordsAfterASoftLineBreak(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "A live soft break", "The tide\n")
	peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	comment := peerCurrentComment(t, handler, peer, issue.Key, func(tree *pmdoc.Node, mark pmdoc.Mark) {
		tree.Children[0].Children = []*pmdoc.Node{
			{Type: "text", Text: "The tide"}, {Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(true)}}},
			{Type: "text", Text: "turns here", Marks: []pmdoc.Mark{mark}},
		}
	})
	peer.barrier(t)
	live, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil || len(live.Children[0].Children) != 3 || live.Children[0].Children[1].Type != "hardbreak" {
		t.Fatalf("live document lacks the inline soft break: %#v, %v", live, err)
	}
	if hardbreak, _ := live.Children[0].Children[1].Attrs.Core.(pmdoc.HardbreakAttrs); !hardbreak.IsInline.Or(false) {
		t.Fatalf("live document's hard break is not inline: %#v", live.Children[0].Children[1].Attrs)
	}
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	requireSourceMarks(t, read.Tree, map[string]string{comment.Anchor.MarkID: "turns here"})
}

func TestTheTextReadsTreeMarksTheSecondOfTwoParagraphsTheRenderingNormalizes(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Two normalized paragraphs", "First\n\nSecond\n")
	peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	comment := peerCurrentComment(t, handler, peer, issue.Key, func(tree *pmdoc.Node, mark pmdoc.Mark) {
		tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "a\nb"}}
		tree.Children[1].Children = []*pmdoc.Node{
			{Type: "text", Text: "a\n"}, {Type: "text", Text: "b", Marks: []pmdoc.Mark{mark}}, {Type: "text", Text: "\n"},
		}
	})
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	if len(read.Tree.Content) != 2 {
		t.Fatalf("served %d paragraphs, want 2", len(read.Tree.Content))
	}
	requireSourceMarks(t, &read.Tree.Content[0], nil)
	requireSourceMarks(t, &read.Tree.Content[1], map[string]string{comment.Anchor.MarkID: "b"})
}

func TestTheTextReadsTreeMarksTheThirdItemOfTheSecondOfTwoLists(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Two adjacent lists", "- first\n- second\n- third\n\nDivider.\n\n- fourth\n- fifth\n- sixth\n")
	peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	comment := peerCurrentComment(t, handler, peer, issue.Key, func(tree *pmdoc.Node, mark pmdoc.Mark) {
		tree.Children = []*pmdoc.Node{tree.Children[0], tree.Children[2]}
		for i, words := range [2][3]string{{"a\n", "b c", "hit"}, {"ab\n", "c", "hit"}} {
			for j, text := range words {
				run := tree.Children[i].Children[j].Children[0].Children[0]
				run.Text = text
				if i == 1 && j == 2 {
					run.Marks = []pmdoc.Mark{mark}
				}
			}
		}
	})
	read := readSourceText(t, handler, issue.PrimaryArtifactID, true, false)
	if len(read.Tree.Content) != 2 || len(read.Tree.Content[1].Content) != 3 {
		t.Fatalf("served tree does not hold two lists with three items each: %#v", read.Tree.Content)
	}
	requireSourceMarks(t, &read.Tree.Content[0], nil)
	requireSourceMarks(t, &read.Tree.Content[1].Content[2], map[string]string{comment.Anchor.MarkID: "hit"})
	requireSourceMarks(t, read.Tree, map[string]string{comment.Anchor.MarkID: "hit"})
}

type currentReadFoldCounter struct {
	docs.VersionedStore
	folds atomic.Int64
}

func (s *currentReadFoldCounter) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	s.folds.Add(1)
	return s.VersionedStore.LoadDocument(ctx, room)
}

func TestAColdTextReadsTreeMarksACommentOnACacheHit(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Cached cold anchor", "Come back to the sandbar.")
	id := issue.PrimaryArtifactID
	anchor := sourceComment(t, handler, issue.Key, id, "the sandbar")
	settledSourceWork(t, documents)
	persistence := &currentReadFoldCounter{VersionedStore: docs.NewPgVersioned(database)}
	cold := docs.New(docs.Deps{Store: database, Persistence: persistence, Identity: headerIdentity(database), Settle: pastTheRun})
	shutDownAtEnd(t, cold)
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: headerIdentity(database), Docs: cold, ServerURL: "https://dispatch.example",
	})
	if err != nil {
		t.Fatalf("new API dependencies for a cold reader: %v", err)
	}
	coldHandler := http.NewServeMux()
	testcleanup.Add(t, Register(coldHandler, t.Context(), deps).Wait)
	first := readSourceText(t, coldHandler, id, true, false)
	if got := persistence.folds.Load(); got != 1 {
		t.Errorf("first cold text read folded history %d times, want 1", got)
	}
	second := readSourceText(t, coldHandler, id, true, false)
	if got := persistence.folds.Load(); got != 1 {
		t.Errorf("second cold text read left %d folds, want 1", got)
	}
	if rooms := cold.ResidentRooms(); len(rooms) != 0 {
		t.Errorf("cold reads opened rooms: %v", rooms)
	}
	if first.Token != second.Token {
		t.Errorf("unchanged document returned different tokens: %s and %s", first.Token, second.Token)
	}
	requireSourceMarks(t, second.Tree, map[string]string{anchor.MarkID: "the sandbar"})
}

func TestTheTextReadsTreeLeavesOffAMarkWhoseCommentTheCommentReadDoesNotReturn(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Marks visible to the reader", "First "+currentTwinWords+".\n\nSecond "+currentTwinWords+".\n\n"+currentTable+"\nA tern rests beside a heron and a plover.")
	id := issue.PrimaryArtifactID
	first := currentComment(t, handler, issue.Key, id, map[string]any{"quote": currentTwinWords, "occurrence": 1}, nil)
	second := currentComment(t, handler, issue.Key, id, map[string]any{"quote": currentCell}, nil)
	suggestion := currentComment(t, handler, issue.Key, id, map[string]any{"quote": "tern"}, new("gull"))
	ask := currentAnchoredAsk(t, handler, issue.Key, id, "heron")
	missing := uuid.NewString()
	writeBrowserMark(t, database, documents, id, docs.MarkSpec{Kind: docs.MarkComment, ID: missing, By: currentMarkAuthor}, "plover")
	for _, commentID := range []string{first.ID, second.ID, suggestion.ID, missing} {
		want := http.StatusOK
		if commentID == missing {
			want = http.StatusNotFound
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+commentID, nil, "bob")
		if response.Code != want {
			t.Fatalf("comment read of %s: status=%d body=%s, want %d", commentID, response.Code, response.Body.String(), want)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+id+"/text", nil)
	request.Header.Set("X-Dispatch-User", "bob")
	request.Header.Set("Dispatch-Trees", "1")
	request.Header.Set(contracts.DispatchMarksHeader, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("read as bob: status=%d body=%s", response.Code, response.Body.String())
	}
	read := decodeBody[sourceTextAnswer](t, response)
	if read.Tree == nil {
		t.Fatalf("text read gave no markdown_tree: %s", response.Body.String())
	}
	want := map[string]drawnAnchor{
		first.Anchor.MarkID: {docs.MarkComment, currentTwinWords}, second.Anchor.MarkID: {docs.MarkComment, currentCell},
		suggestion.Anchor.MarkID: {docs.MarkSuggestion, "tern"}, ask: {docs.MarkAsk, "heron"},
	}
	for markID, expected := range want {
		requireCurrentMark(t, read.Tree, markID, expected, nil)
	}
	for markID, mark := range currentAnchorMarks(read.Tree) {
		if _, expected := want[markID]; !expected {
			t.Errorf("served unexpected mark %q over %q (missing comment mark: %q)", markID, mark.text, missing)
		}
	}
}

func TestTheTextReadsMarkdownAndItsStoredTreesHoldNoAnchorMark(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Anchors stay out of Markdown", unshownText("A tern meets a heron and a plover."))
	id := issue.PrimaryArtifactID
	before := readSourceText(t, handler, id, true, false).Markdown
	comment := sourceComment(t, handler, issue.Key, id, "tern")
	suggestion := currentComment(t, handler, issue.Key, id, map[string]any{"quote": "heron"}, new("knot"))
	ask := currentAnchoredAsk(t, handler, issue.Key, id, "plover")
	version := sourceNamedVersion(t, handler, id)
	settledSourceWork(t, documents)
	requireStoredSourceRows(t, database, id, version.Number, true)
	read := readSourceText(t, handler, id, true, false)
	if read.Markdown != before {
		t.Errorf("serving anchors changed markdown from %q to %q", before, read.Markdown)
	}
	for markID, expected := range map[string]drawnAnchor{
		comment.MarkID: {docs.MarkComment, "tern"}, suggestion.Anchor.MarkID: {docs.MarkSuggestion, "heron"}, ask: {docs.MarkAsk, "plover"},
	} {
		requireCurrentMark(t, read.Tree, markID, expected, nil)
	}
	var rows, marked int
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where jsonb_path_exists(convert_from(tree, 'UTF8')::jsonb, '$.**.marks[*] ? (@.type == "proofComment" || @.type == "proofSuggestion" || @.type == "dispatchAsk")')) from text_trees`).Scan(&rows, &marked); err != nil {
		t.Fatal(err)
	}
	if rows == 0 || marked != 0 {
		t.Errorf("text_trees stores %d trees, %d with anchor marks; want nonempty and no anchor marks", rows, marked)
	}
}

// A tree read that does not send `Dispatch-Marks: 1`, as every page of a release before the
// header, is served each top-level block's live id and no anchor mark; the same read with the
// header is served the comment's, the suggestion's and the anchored ask's marks. Either answer
// names the header in Vary, so no cache hands one reader the answer written for the other. Both
// the v1 text read and the v2 artifact read with include=text serve the tree so.
func TestATreeReadWithoutTheMarksHeaderServesIDsAndNoMark(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Marks only under their header", "A tern rests.\n\nA heron and a plover feed.\n")
	id := issue.PrimaryArtifactID
	comment := sourceComment(t, handler, issue.Key, id, "tern")
	suggestion := currentComment(t, handler, issue.Key, id, map[string]any{"quote": "heron"}, new("egret"))
	ask := currentAnchoredAsk(t, handler, issue.Key, id, "plover")
	ids := sourceLiveIDs(t, connectBrowserPeer(t, documents, id))
	if len(ids) != 2 || slices.Contains(ids, "") {
		t.Fatalf("live fixture needs two blocks, each with an id: %q", ids)
	}
	marked := map[string]drawnAnchor{
		comment.MarkID: {docs.MarkComment, "tern"}, suggestion.Anchor.MarkID: {docs.MarkSuggestion, "heron"}, ask: {docs.MarkAsk, "plover"},
	}
	for _, route := range []struct{ name, target string }{
		{"v1 text", "/api/v1/artifacts/" + id + "/text"}, {"v2 artifact", "/api/v2/artifacts/" + id + "?include=text"},
	} {
		for _, marks := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s marks=%t", route.name, marks), func(t *testing.T) {
				response := currentTextRequest(t, handler, route.target, marks)
				if vary := response.Header().Values("Vary"); !slices.Contains(vary, contracts.DispatchMarksHeader) {
					t.Errorf("Vary = %v, want %s named in it", vary, contracts.DispatchMarksHeader)
				}
				read := decodeBody[sourceTextAnswer](t, response)
				if read.Tree == nil {
					t.Fatalf("no markdown_tree: %s", response.Body.String())
				}
				requireSourceIDs(t, read.Tree, ids)
				served := currentAnchorMarks(read.Tree)
				if !marks {
					for markID, mark := range served {
						t.Errorf("served mark %q of kind %s over %q, want no anchor mark", markID, mark.kind, mark.text)
					}
					return
				}
				for markID, want := range marked {
					requireCurrentMark(t, read.Tree, markID, want, nil)
				}
				if len(served) != len(marked) {
					t.Errorf("served marks %v, want only %v", served, marked)
				}
			})
		}
	}
}

func TestTheTextReadsTreeCarriesEachMarksState(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Anchor states", currentTable+"\nInserted words, deleted words, shared replacement, legacy words, alpha and omega.")
	id := issue.PrimaryArtifactID
	comment := currentComment(t, handler, issue.Key, id, map[string]any{"quote": currentCell}, nil)
	commentID := comment.Anchor.MarkID
	commentTime := awaitMarkProjection(t, database, id, commentID)["createdAt"]
	if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(commentTime)); err != nil {
		t.Fatalf("comment projection createdAt=%v: %v", commentTime, err)
	}
	open := readSourceText(t, handler, id, true, false)
	requireCurrentMark(t, open.Tree, commentID, drawnAnchor{docs.MarkComment, currentCell}, map[string]any{"resolved": false, "createdAt": commentTime})
	act := func(comment model.Comment, action string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/"+action, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s comment %s: status=%d body=%s", action, comment.ID, response.Code, response.Body.String())
		}
	}
	act(comment, "resolve")

	type pendingMark struct {
		id, kind, quote, content, when string
	}
	pending := []pendingMark{
		{kind: "insert", quote: "Inserted words", content: "Inserted words", when: "2026-01-01T00:00:01Z"},
		{kind: "delete", quote: "deleted words", when: "2026-01-01T00:00:02Z"},
		{kind: "replace", quote: "shared replacement", content: "first replacement", when: "2026-01-01T00:00:03Z"},
		{kind: "replace", quote: "shared replacement", content: "later replacement", when: "2026-01-01T00:00:04Z"},
		{kind: "replace", quote: "legacy words", content: "legacy replacement", when: "2026-01-01T00:00:05Z"},
	}
	for i := range pending {
		row := &pending[i]
		row.id = uuid.NewString()
		mark := currentBrowserMark(docs.MarkSuggestion, row.id, row.kind)
		writeBrowserMark(t, database, documents, id, docs.MarkSpec{Kind: docs.MarkSuggestion, ID: row.id, Attrs: &mark.Attrs}, row.quote)
		currentComment(t, handler, issue.Key, id, map[string]any{"mark_id": row.id}, &row.content)
		func() {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin projection of the pending %s suggestion: %v", row.kind, err)
			}
			defer tx.Rollback(t.Context())
			ctx, ledger := documents.Join(t.Context(), tx)
			defer ledger.Discard()
			if err := documents.ProjectMark(ctx, id, row.id, docs.MarkRecord{
				Kind: row.kind, By: "user:alice", Text: "Review this suggestion", CreatedAt: row.when, Status: "pending", Content: row.content,
			}, currentMarkAuthor); err != nil {
				t.Fatalf("project pending %s suggestion: %v", row.kind, err)
			}
			if err := ledger.Commit(t.Context()); err != nil {
				t.Fatalf("commit projection of the pending %s suggestion: %v", row.kind, err)
			}
		}()
	}
	legacy := pending[len(pending)-1]
	// Add an update to the stored history as an old document would carry it. Current
	// producers write createdAt, so create the at-only entry directly in the marks map.
	persistence := docs.NewPgVersioned(database)
	loaded, err := persistence.Load(t.Context(), id)
	if err != nil {
		t.Fatalf("load the history for the legacy mark: %v", err)
	}
	legacyDoc := crdt.New()
	if err := crdt.ApplyUpdateV1(legacyDoc, loaded.Update, nil); err != nil {
		t.Fatalf("fold the history for the legacy mark: %v", err)
	}
	margin := legacyDoc.GetMap("marks")
	update := docspeer.Transact(legacyDoc, func(tx *crdt.Transaction) {
		margin.Set(tx, legacy.id, map[string]any{
			"kind": legacy.kind, "by": "user:alice", "status": "pending", "content": legacy.content, "at": legacy.when,
		})
	})
	if _, err := persistence.AppendUpdatesWithCredit(t.Context(), id, []docs.BrowserUpdate{{Update: update}}); err != nil {
		t.Fatalf("append the legacy mark record: %v", err)
	}
	accepted := currentComment(t, handler, issue.Key, id, map[string]any{"quote": "alpha"}, new("beta"))
	rejected := currentComment(t, handler, issue.Key, id, map[string]any{"quote": "omega"}, new("delta"))
	act(accepted, "accept")
	act(rejected, "reject")
	settledSourceWork(t, documents)
	connectBrowserPeer(t, documents, id)

	expected := map[string]map[string]any{commentID: {"resolved": true, "createdAt": commentTime}}
	for _, row := range pending {
		projection, found := findMarkProjection(t, database, id, row.id)
		if !found {
			t.Fatalf("durable margin record for %s is absent", row.id)
		}
		key := "createdAt"
		if row.id == legacy.id {
			key = "at"
			if _, exists := projection["createdAt"]; exists {
				t.Errorf("legacy margin record unexpectedly holds createdAt: %v", projection)
			}
		}
		if projection[key] != row.when {
			t.Errorf("margin record for %s has %s=%v, want %s", row.id, key, projection[key], row.when)
		}
		attrs := map[string]any{"kind": row.kind, "status": "pending", "createdAt": projection[key], "content": row.content}
		if row.kind == "delete" {
			attrs["content"] = nil
		}
		expected[row.id] = attrs
	}
	coldHandler, cold := newerBuildDocuments(t, database, pastTheRun)
	readSourceText(t, coldHandler, id, true, false) // Fill the cold read cache before checking it.
	for _, reader := range []struct {
		name    string
		handler http.Handler
	}{{"resident", handler}, {"cold cache hit", coldHandler}} {
		t.Run(reader.name, func(t *testing.T) {
			read := readSourceText(t, reader.handler, id, true, false)
			requireCurrentMark(t, read.Tree, commentID, drawnAnchor{docs.MarkComment, currentCell}, expected[commentID])
			for _, row := range pending {
				requireCurrentMark(t, read.Tree, row.id, drawnAnchor{docs.MarkSuggestion, row.quote}, expected[row.id])
			}
			marks := currentAnchorMarks(read.Tree)
			for _, comment := range []model.Comment{accepted, rejected} {
				if mark, found := marks[comment.Anchor.MarkID]; found {
					t.Errorf("settled suggestion %s still marks %q", comment.Anchor.MarkID, mark.text)
				}
			}
		})
	}
	if rooms := cold.ResidentRooms(); len(rooms) != 0 {
		t.Errorf("cold state reads opened rooms: %v", rooms)
	}
	for _, row := range []struct {
		comment  model.Comment
		accepted bool
	}{{accepted, true}, {rejected, false}} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+row.comment.ID, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("get settled suggestion: status=%d body=%s", response.Code, response.Body.String())
		}
		stored := decodeBody[struct{ Comment model.Comment }](t, response).Comment
		if stored.Suggestion == nil || stored.Suggestion.Accepted == nil || *stored.Suggestion.Accepted != row.accepted {
			t.Errorf("settled suggestion %s record = %#v, want accepted=%t", stored.ID, stored.Suggestion, row.accepted)
		}
	}
}
