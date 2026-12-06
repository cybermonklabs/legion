package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const currentIDDocument = "# Birds\n\nOn the shore.\n\nOn the shore.\n\n- first\n- second\n\n" + currentTable

func TestTheTextReadsTreeNamesTheLiveBlockEachNodeDraws(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Block positions", currentIDDocument)
	id := issue.PrimaryArtifactID
	want := sourceLiveIDs(t, connectBrowserPeer(t, documents, id))
	if len(want) != 5 || want[1] == want[2] {
		t.Fatalf("live fixture needs five blocks and two distinct paragraph IDs: %q", want)
	}
	read := readSourceText(t, handler, id, true, false)
	var types []string
	for _, node := range read.Tree.Content {
		types = append(types, node.Type)
	}
	if !slices.Equal(types, []string{"heading", "paragraph", "paragraph", "bullet_list", "table"}) {
		t.Errorf("served top-level types = %q", types)
	}
	requireSourceIDs(t, read.Tree, want)
}

func TestTheTextReadsTreeNamesEachTopLevelBlocksLiveID(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "IDs on every text read", currentIDDocument)
	id := issue.PrimaryArtifactID
	peer := connectBrowserPeer(t, documents, id)
	before := sourceLiveIDs(t, peer)
	coldHandler, cold := newerBuildDocuments(t, database, xidFixtureSettlesNothing)
	t.Run("cold", func(t *testing.T) {
		requireSourceIDs(t, readSourceText(t, coldHandler, id, true, false).Tree, before)
		if rooms := cold.ResidentRooms(); len(rooms) != 0 {
			t.Errorf("cold read opened rooms %v", rooms)
		}
	})
	peer.appendParagraph(t, "A new paragraph.")
	after := sourceLiveIDs(t, peer)
	if len(after) != len(before)+1 {
		t.Fatalf("the browser's edit did not add a block: %q -> %q", before, after)
	}
	t.Run("unsettled resident", func(t *testing.T) {
		requireSourceIDs(t, readSourceText(t, handler, id, true, false).Tree, after)
	})
	version := sourceNamedVersion(t, handler, id)
	settledSourceWork(t, documents)
	requireStoredSourceRows(t, database, id, version.Number, true)
	t.Run("settled resident with stored display tree", func(t *testing.T) {
		requireSourceIDs(t, readSourceText(t, handler, id, true, false).Tree, after)
	})
}

func TestTwoDocumentsOfOneTextEachServeTheirOwnIDs(t *testing.T) {
	t.Parallel()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "One cached text, two documents", "Context.")
	const words = "A tern rests at the sandbar.\n"
	first := createIssueDocument(t, handler, issue.Key, "first.md", words)
	second := createIssueDocument(t, handler, issue.Key, "second.md", words)
	firstMark := sourceComment(t, handler, issue.Key, first.ID, "tern")
	secondMark := sourceComment(t, handler, issue.Key, second.ID, "sandbar")
	firstIDs := sourceLiveIDs(t, connectBrowserPeer(t, documents, first.ID))
	secondIDs := sourceLiveIDs(t, connectBrowserPeer(t, documents, second.ID))
	if slices.Equal(firstIDs, secondIDs) || firstMark.MarkID == secondMark.MarkID {
		t.Fatalf("fixtures share IDs or marks: %q and %q, %s and %s", firstIDs, secondIDs, firstMark.MarkID, secondMark.MarkID)
	}
	firstVersion := sourceNamedVersion(t, handler, first.ID)
	secondVersion := sourceNamedVersion(t, handler, second.ID)
	settledSourceWork(t, documents)
	firstText, _ := requireStoredSourceRows(t, database, first.ID, firstVersion.Number, true)
	secondText, _ := requireStoredSourceRows(t, database, second.ID, secondVersion.Number, true)
	if firstText != secondText {
		t.Fatalf("fixtures do not share a text cache key: %q and %q", firstText, secondText)
	}
	for _, row := range []struct {
		name, id string
		ids      []string
		marks    map[string]string
	}{
		{"first", first.ID, firstIDs, map[string]string{firstMark.MarkID: "tern"}},
		{"second", second.ID, secondIDs, map[string]string{secondMark.MarkID: "sandbar"}},
		{"first again", first.ID, firstIDs, map[string]string{firstMark.MarkID: "tern"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := readSourceText(t, handler, row.id, true, false)
			if read.Markdown != firstText {
				t.Errorf("served markdown %q, want shared stored text %q", read.Markdown, firstText)
			}
			requireSourceIDs(t, read.Tree, row.ids)
			requireSourceMarks(t, read.Tree, row.marks)
		})
	}
}

func TestEveryCurrentTextReadServesLiveBlockIDsAndMarks(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Inventory of current text reads", "Context.")
	issueDoc := createIssueDocument(t, handler, issue.Key, "issue.md", "A sandpiper lands.\n")
	issueMark := sourceComment(t, handler, issue.Key, issueDoc.ID, "sandpiper")
	projectDoc := createProjectDocument(t, handler, "TEST", "project.md", "A sandpiper lands.\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+projectDoc.ID+"/comments", map[string]any{
		"body": "Review this", "anchor": map[string]any{"artifact": projectDoc.ID, "quote": "sandpiper"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("anchor project document comment: status=%d body=%s", created.Code, created.Body.String())
	}
	projectMark := decodeBody[model.Comment](t, created).Anchor
	if projectMark == nil || projectMark.MarkID == "" {
		t.Fatalf("project comment has no anchor mark: %s", created.Body.String())
	}
	issueIDs := sourceLiveIDs(t, connectBrowserPeer(t, documents, issueDoc.ID))
	projectIDs := sourceLiveIDs(t, connectBrowserPeer(t, documents, projectDoc.ID))

	walked := 0
	for _, route := range readOnlyTable() {
		if route.Method != http.MethodGet {
			continue
		}
		shape := reflect.TypeOf(route.Shape.Response)
		if shape == nil || shape.Kind() != reflect.Struct {
			continue
		}
		items, paged := shape.FieldByName("Items")
		if paged && items.Type.Kind() == reflect.Slice {
			shape = items.Type.Elem()
		}
		if shape.Kind() != reflect.Struct {
			continue
		}
		if _, found := shape.FieldByName("MarkdownTree"); !found {
			continue
		}
		if _, found := shape.FieldByName("Token"); !found {
			continue
		}
		// A past version's embedded Token is for file or image bytes, not current document text.
		if _, found := shape.FieldByName("Unsettled"); !found {
			continue
		}
		if route.Version == apiV2 {
			query := reflect.TypeOf(route.Query)
			if query == nil || query.Kind() != reflect.Struct {
				continue
			}
			include, ok := query.FieldByName("Include")
			if !ok || !slices.Contains(strings.Split(include.Tag.Get("enum"), ","), "text") {
				continue
			}
		}
		walked++
		t.Run(route.Pattern, func(t *testing.T) {
			artifact, owner, ids, mark := issueDoc, issue.Key, issueIDs, issueMark.MarkID
			if strings.Contains(route.Pattern, "/projects/{key}/") {
				artifact, owner, ids, mark = projectDoc, "TEST", projectIDs, projectMark.MarkID
			}
			target := strings.NewReplacer("{id}", artifact.ID, "{key}", owner, "{slug}", url.PathEscape(artifact.Slug)).Replace(route.Pattern)
			if strings.Contains(target, "{") {
				t.Fatalf("no document fixture for parameters of %s", route.Pattern)
			}
			if route.Version == apiV2 {
				target += "?include=text"
				if paged {
					target += "&slug=" + url.QueryEscape(artifact.Slug)
				}
			}
			response := currentTextRequest(t, handler, target, true)
			if vary := response.Header().Values("Vary"); !slices.Contains(vary, contracts.DispatchMarksHeader) {
				t.Errorf("GET %s: Vary = %v, want %s named in it", target, vary, contracts.DispatchMarksHeader)
			}
			var answer sourceTextAnswer
			if paged {
				page := decodeBody[page[sourceTextAnswer]](t, response)
				if len(page.Items) != 1 {
					t.Fatalf("GET %s returned %d items, want 1", target, len(page.Items))
				}
				answer = page.Items[0]
			} else {
				answer = decodeBody[sourceTextAnswer](t, response)
			}
			if answer.Token == "" || answer.Tree == nil || !strings.Contains(answer.Markdown, "sandpiper") {
				t.Fatalf("GET %s did not answer the fixture's current text and tree: %s", target, response.Body.String())
			}
			requireSourceIDs(t, answer.Tree, ids)
			requireSourceMarks(t, answer.Tree, map[string]string{mark: "sandpiper"})
		})
	}
	if walked == 0 {
		t.Error("the mounted table yielded no GET routes answering the current text and tree")
	}
}

func TestTheTextReadsTreeIDsEqualItsBlocksEntries(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "One read for IDs and blocks", currentIDDocument)
	id := issue.PrimaryArtifactID
	requirePairs := func(t *testing.T, wantText []string) {
		t.Helper()
		response := treesRequest(t, handler, "/api/v1/artifacts/"+id+"/text?blocks=true", true)
		answer := decodeBody[struct {
			sourceTextAnswer
			Blocks []model.ArtifactBlock
		}](t, response)
		if answer.Tree == nil || len(answer.Tree.Content) != len(wantText) {
			t.Fatalf("want %d top-level nodes: %s", len(wantText), response.Body.String())
		}
		var outer []model.ArtifactBlock
		for _, block := range answer.Blocks {
			nested := false
			for _, other := range answer.Blocks {
				if other.From <= block.From && block.To <= other.To && (other.From < block.From || block.To < other.To) {
					nested = true
					break
				}
			}
			if !nested {
				outer = append(outer, block)
			}
		}
		if len(outer) != len(wantText) {
			t.Fatalf("%d outermost blocks, want %d: %+v", len(outer), len(wantText), outer)
		}
		var ids []string
		for i, block := range outer {
			ids = append(ids, block.ID)
			if block.From < 0 || block.To > len(answer.Markdown) || block.From >= block.To || !strings.Contains(answer.Markdown[block.From:block.To], wantText[i]) {
				t.Errorf("outer block %s range [%d,%d) does not cover %q in %q", block.ID, block.From, block.To, wantText[i], answer.Markdown)
			}
		}
		requireSourceIDs(t, answer.Tree, ids)
	}
	t.Run("before the peer edit", func(t *testing.T) {
		requirePairs(t, []string{"Birds", "On the shore.", "On the shore.", "first", currentCell})
	})
	peer := connectBrowserPeer(t, documents, id)
	peer.appendParagraph(t, "A new live block.")
	peer.barrier(t)
	t.Run("after the peer edit", func(t *testing.T) {
		requirePairs(t, []string{"Birds", "On the shore.", "On the shore.", "first", currentCell, "A new live block."})
	})
	t.Run("empty document", func(t *testing.T) {
		empty := emptyDocument(t, handler, issue.Key, "Empty notes")
		target := "/api/v1/artifacts/" + empty.ID + "/text?blocks=true"
		for _, trees := range []bool{false, true} {
			response := treesRequest(t, handler, target, trees)
			if _, exists := valueAt(t, response, "markdown_tree"); exists {
				t.Errorf("empty document with trees=%t returned a markdown_tree", trees)
			}
			if blocks, exists := valueAt(t, response, "blocks"); !exists || string(blocks) != "[]" {
				t.Errorf("empty document with trees=%t returned blocks %s (present: %t), want []", trees, blocks, exists)
			}
		}
	})
}

func TestTwinsThatShareAnIDTakeNoCommentOnTheFirst(t *testing.T) {
	t.Parallel()
	r := newQuotedCommentRig(t, "A tern lands.\n\nAn independent paragraph.\n")
	initial := r.read(t)
	firstID, words := initial.block(t, 0)
	otherID, _ := initial.block(t, 1)
	peer := r.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error {
		first := tree.Children[0]
		copy := &pmdoc.Node{Type: first.Type, Attrs: pmdoc.Attrs{pmdoc.BlockIDAttr: firstID}, Children: []*pmdoc.Node{{Type: "text", Text: words}}}
		tree.Children = slices.Insert(tree.Children, 1, copy)
		return nil
	})
	if ids := sourceLiveIDs(t, peer); !slices.Equal(ids, []string{firstID, firstID, otherID}) {
		t.Fatalf("browser did not write identical block IDs: %q", ids)
	}
	before := r.read(t)
	requireSourceIDs(t, before.Tree, []string{"", "", otherID})
	for _, twin := range []int{0, 1} {
		if id, text := quotedBlock(t, before.Tree, twin); id != "" || text != words {
			t.Fatalf("before repair, twin %d has id=%q text=%q, want no usable id and %q", twin, id, text, words)
		}
	}
	requireSourceMarks(t, before.Tree, nil)
	// Run settlement's repair without waiting out the room's settle delay.
	settleDocumentNow(t, r.documents, r.database, r.artifact)
	repaired := r.read(t)
	secondID, twin := repaired.block(t, 1)
	if secondID == firstID || secondID == otherID || twin != words {
		t.Fatalf("second twin after repair = %q (%q), want a new ID and %q", secondID, twin, words)
	}
	wantIDs := []string{firstID, secondID, otherID}
	requireSourceIDs(t, repaired.Tree, wantIDs)
	const prefix, suffix = "A ", " lands."
	quote := strings.TrimSuffix(strings.TrimPrefix(twin, prefix), suffix)
	anchor := quotedToken("spec", quote, repaired.Token, quotedPlace(secondID, secondID, prefix, suffix))
	after, markID := r.lands(t, r.issueRoute(), anchor, quotedMarkPiece{secondID, prefix, quote})
	requireSourceIDs(t, after, wantIDs)
	if len(after.Content) != len(wantIDs) {
		t.Fatalf("repaired read gave %d blocks, want %d", len(after.Content), len(wantIDs))
	}
	requireSourceMarks(t, &after.Content[0], nil)
	requireSourceMarks(t, &after.Content[1], map[string]string{markID: quote})
}

func TestAParagraphWithNoProvedIDKeepsItsMark(t *testing.T) {
	t.Parallel()
	handler, _, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", "Marks on duplicated block IDs", "A red knot rests.\n\nA heron flies.\n")
	id := issue.PrimaryArtifactID
	peer := connectBrowserPeer(t, documents, id)
	first := sourceComment(t, handler, issue.Key, id, "red knot")
	second := sourceComment(t, handler, issue.Key, id, "heron")
	peer.barrier(t)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children[1].Attrs[pmdoc.BlockIDAttr] = tree.Children[0].Attrs[pmdoc.BlockIDAttr]
		return nil
	})
	ids := sourceLiveIDs(t, peer)
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("live fixture needs two paragraphs sharing an ID, got %q", ids)
	}
	read := readSourceText(t, handler, id, true, false)
	requireSourceIDs(t, read.Tree, []string{"", ""})
	if len(read.Tree.Content) != 2 {
		t.Fatalf("served %d paragraphs, want 2", len(read.Tree.Content))
	}
	requireSourceMarks(t, &read.Tree.Content[0], map[string]string{first.MarkID: "red knot"})
	requireSourceMarks(t, &read.Tree.Content[1], map[string]string{second.MarkID: "heron"})
}

func TestAMarkTheServerCannotPairIsLeftOffAndLogged(t *testing.T) {
	// Not parallel: captureLog swaps the process's default logger.
	logs := captureLog(t)
	documents, handler, _, served := browserDocumentServer(t)
	const first, middle, last = "first tern", "middle stilt", "last heron"
	issue := createInteractionIssue(t, handler, "TEST", "An unpairable display block", first+"\n\n:::plan_task{#middle steps=\"implementer\"}\n"+middle+"\n:::\n\n"+last+"\n")
	id := issue.PrimaryArtifactID
	firstMark := sourceComment(t, handler, issue.Key, id, first)
	middleMark := sourceComment(t, handler, issue.Key, id, middle)
	lastMark := sourceComment(t, handler, issue.Key, id, last)
	peer := connectBrowserPeer(t, documents, id)
	ids := sourceLiveIDs(t, peer)
	// Leave the read unsettled without extending the first paragraph's comment mark.
	peer.edit(t, func(tree *pmdoc.Node) error {
		paragraph := tree.Children[0]
		paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "text", Text: " in flight"})
		return nil
	})
	peer.barrier(t)

	served.currentTextDisplayForTest = func(markdown string, encoded json.RawMessage, sources pmdoc.DisplaySources) (json.RawMessage, pmdoc.DisplaySources) {
		var tree sourceTextNode
		if err := json.Unmarshal(encoded, &tree); err != nil || len(tree.Content) != 3 || len(sources.Blocks) != 3 || len(sources.Textblocks) != 3 {
			t.Errorf("display fixture needs three blocks and textblocks: tree=%s blocks=%v textblocks=%d error=%v", encoded, sources.Blocks, len(sources.Textblocks), err)
			return encoded, sources
		}
		literal := sources.Blocks[1]
		tree.Content[1] = sourceTextNode{Type: "paragraph", Content: []sourceTextNode{{Type: "text", Text: markdown[literal.From:literal.To]}}}
		sources.Textblocks = slices.Clone(sources.Textblocks)
		sources.Textblocks[1] = nil
		updated, err := json.Marshal(tree)
		if err != nil {
			t.Errorf("encode literal display fixture: %v", err)
			return encoded, sources
		}
		return updated, sources
	}
	before := len(logs.String())
	read := readSourceText(t, handler, id, true, false)
	if len(read.Tree.Content) != 3 || read.Tree.Content[1].Type != "paragraph" || len(read.Tree.Content[1].Content) != 1 || !strings.Contains(read.Tree.Content[1].Content[0].Text, ":::plan_task") {
		t.Errorf("middle block did not draw as literal markdown: %#v", read.Tree.Content)
	}
	requireSourceIDs(t, read.Tree, []string{ids[0], "", ids[2]})
	requireSourceMarks(t, read.Tree, map[string]string{firstMark.MarkID: first, lastMark.MarkID: last})
	lines := 0
	for line := range strings.Lines(logs.String()[before:]) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, id) && strings.Contains(line, ids[1]) && strings.Contains(line, middleMark.MarkID) {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("warnings naming the unpairable artifact, block and mark = %d, want 1", lines)
	}
}
