package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// nodeModelNodes is a lens with a verdict and a finding, a pre-mortem with a risk under it, a
// constraint and a run of the command bar, written as alice through the routes, each holding
// markdown in its text, beside one comment of hers whose first line holds an HTML comment, which
// the body mode a comment is read in draws as nothing and the latest mode keeps.
type nodeModelNodes struct {
	comment         model.Comment
	lens, premortem lensInvoked
	finding         lensFinding
	risk            riskWritten
	constraint      constraintRead
	run             goingRequest
}

// writeNodeModelNodes writes the nodes nodeModelNodes names under the rig's issue, as alice.
func writeNodeModelNodes(t *testing.T, rig reasoningRig) nodeModelNodes {
	t.Helper()
	linked := "dispatch://" + rig.issue
	var nodes nodeModelNodes
	nodes.comment = createThreadComment(t, rig.handler, rig.issue, map[string]any{"body": "Check **this** <!-- aside --> first, as " + linked + " says."}, "alice")
	nodes.lens = rig.invoke(rig.spec, "trade-off", "alice", map[string]any{
		"verdict": "Keep **one** region.", "findings": []string{"A second region *doubles* the cost."},
	})
	nodes.finding = nodes.lens.Findings[0]
	nodes.premortem = rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", map[string]any{"verdict": "The *migration* is the risk."})
	nodes.risk = decodeBody[riskWritten](t, postTrees(t, rig.handler, "/api/v1/issues/"+rig.issue+"/risks", map[string]any{
		"lens": nodes.premortem.Address, "heading": "The **migration** locks the table.",
		"early_warning": "Writes queue.", "prevention": "Build the index *concurrently*.",
	}, false, http.StatusCreated))
	nodes.constraint = decodeBody[constraintRead](t, postTrees(t, rig.handler, "/api/v1/issues/"+rig.issue+"/constraints",
		map[string]any{"standard": "RFC **9110**", "reference": "section 9.2.2"}, false, http.StatusCreated))
	nodes.run = decodeBody[goingRequest](t, postTrees(t, rig.handler, "/api/v1/going/requests",
		map[string]any{"words": "Which **risk** comes first?"}, false, http.StatusCreated))
	return nodes
}

// requireTreeOf fails unless tree is the tree pmdoc.ReadForDisplay makes of exactly text in mode.
func requireTreeOf(t *testing.T, what string, tree json.RawMessage, text string, mode pmdoc.DisplayMode) {
	t.Helper()
	if text == "" {
		t.Fatalf("%s holds no text, so its tree proves nothing", what)
	}
	if len(tree) == 0 {
		t.Errorf("%s carries no tree of %q", what, text)
		return
	}
	if got, want := sameShape(t, tree), sameShape(t, pmdoc.DisplayJSON(text, mode)); !bytes.Equal(got, want) {
		t.Errorf("%s carries the tree\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", what, got, text, want)
	}
}

// A person's page names each node by the first line of its text, a cut of a stored text: of a
// comment's body, a lens's verdict, a finding's text, a risk's heading, a constraint's standard and
// a run's words. Both versions of the page answer each title beside its display tree when, and
// only when, the request holds `Dispatch-Trees: 1`, read in the mode of the row's kind - a
// comment's in the body mode its body is read in - and the emitted document declares it.
func TestAPersonsPageTitlesCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	nodes := writeNodeModelNodes(t, rig)
	want := map[string]string{
		nodes.comment.ID: graphstore.KindComment, nodes.lens.ID: graphstore.KindLens, nodes.premortem.ID: graphstore.KindLens,
		nodes.finding.ID: graphstore.KindLensBlock, nodes.risk.ID: graphstore.KindRisk,
		nodes.constraint.ID: graphstore.KindConstraint, nodes.run.ID: graphstore.KindInteraction,
	}
	for _, target := range []string{"/api/v1/people/alice/nodes", "/api/v2/nodes?person=alice"} {
		var page struct {
			Rows  []personNode `json:"rows"`
			Items []personNode `json:"items"`
		}
		if err := json.Unmarshal(treesRequest(t, rig.handler, target, true).Body.Bytes(), &page); err != nil {
			t.Fatalf("decode GET %s: %v", target, err)
		}
		listed := map[string]bool{}
		for _, row := range slices.Concat(page.Rows, page.Items) {
			kind, written := want[row.ID]
			if !written {
				continue
			}
			listed[row.ID] = true
			if row.Kind != kind {
				t.Errorf("GET %s lists %s as a %s, want a %s", target, row.ID, row.Kind, kind)
			}
			requireTreeOf(t, "GET "+target+": the title of "+row.ID, json.RawMessage(row.TitleTree), row.Title, texttrees.ModeOfKind(row.Kind))
		}
		for id, kind := range want {
			if !listed[id] {
				t.Errorf("GET %s lists no row of the %s %s", target, kind, id)
			}
		}
		requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))
	}

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	requireTreeInAnswerSchema(t, document, "/api/v1/people/{login}/nodes", "rows.0.title_tree")
}

// The batched reference read names a lens, a risk, a constraint and a run of the command bar by
// the head of its stored text - a lens's verdict, a risk's heading, a constraint's standard, a
// run's words - and a lens kind by its words (nameTreeKinds). Both versions answer each such name
// beside its display tree when, and only when, the request holds `Dispatch-Trees: 1`, and a read
// of those members alone is answered an ETag of its own with the trees; a finding, a member of
// kind block, carries the tree of its whole text instead and none of its name. The emitted
// document declares the name's tree.
func TestANodeModelReferenceTargetCarriesItsNameTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	nodes := writeNodeModelNodes(t, rig)
	named := []string{
		nodes.lens.Address, nodes.risk.Address, nodes.constraint.Address,
		"dispatch://" + graphstore.KindInteraction + "/" + nodes.run.ID, "dispatch://" + graphstore.KindLensKind + "/trade-off",
	}
	references := append(slices.Clone(named), nodes.finding.Address)
	for _, route := range referenceTargetsRoutes {
		target := route.target(references...)
		carrying, members, _ := route.read(t, rig.handler, references, listReadOptions{trees: true})
		if carrying.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, carrying.Code, carrying.Body.String())
		}
		for index, member := range members[:len(named)] {
			if member.Gone {
				t.Fatalf("GET %s answers %s gone: %+v", target, named[index], member)
			}
			requireTreeOf(t, "GET "+target+": the name of "+named[index], json.RawMessage(member.NameTree), member.Name,
				texttrees.ModeOfKind(member.Kind))
		}
		if finding := members[len(named)]; finding.Gone || len(finding.TextTree) == 0 || len(finding.NameTree) != 0 {
			t.Errorf("GET %s answers the finding %s as %+v, want its text_tree and no name_tree", target, nodes.finding.Address, finding)
		}
		requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))
		// The finding's text_tree alone sets apart the tags of a read that names it, so the name's
		// tree is what must set apart the tags of a read of the named members alone.
		alone := route.target(named...)
		withTrees := treesRequest(t, rig.handler, alone, true).Header().Get("ETag")
		withoutTrees := treesRequest(t, rig.handler, alone, false).Header().Get("ETag")
		if withTrees == "" || withoutTrees == "" || withTrees == withoutTrees {
			t.Errorf("GET %s answers the ETag %q with the trees and %q without them, want two tags", alone, withTrees, withoutTrees)
		}
	}

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	requireTreeInAnswerSchema(t, document, "/api/v1/reference-targets", "targets.0.name_tree")
}

// A lens is named by the head of its verdict (nameTreeKinds), a cut, so a display formula that
// opens before the cut and closes after it is drawn as text in the name's tree by both versions
// of the batched reference read: on a build that creates math as on an ordinary one, the tree is
// the ordinary build's tree of the name, its `$$` text and no formula.
func TestANodeModelReferenceTargetsNameTreeDrawsAFormulaItsCutLeavesOpenAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	eachBuild(t, func(t *testing.T, _ bool) {
		rig := newReasoningRig(t)
		verdict := "Keep one region.\n\n$$\n" + strings.Repeat("x+", 240) + "y\n$$\n"
		lens := rig.invoke(rig.spec, "trade-off", "alice", map[string]any{"verdict": verdict})
		for _, route := range referenceTargetsRoutes {
			target := route.target(lens.Address)
			carrying, members, _ := route.read(t, rig.handler, []string{lens.Address}, listReadOptions{trees: true})
			if carrying.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, carrying.Code, carrying.Body.String())
			}
			member := members[0]
			if member.Gone || !strings.HasPrefix(verdict, member.Name) || strings.Count(member.Name, "$$") != 1 || len(member.NameTree) == 0 {
				t.Fatalf("GET %s answers the lens as %+v, want it named by a head of its verdict that stops inside the formula, with the name's tree", target, member)
			}
			tree := json.RawMessage(member.NameTree)
			if formulas := mathCutTreeSources(t, member.NameTree); len(formulas) != 0 {
				t.Errorf("GET %s: the lens's name_tree draws the formulas %q, want the formula its cut leaves open drawn as text", target, formulas)
			}
			want := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(member.Name, texttrees.ModeOfKind(member.Kind))
			if !bytes.Equal(sameShape(t, tree), sameShape(t, want)) {
				t.Errorf("GET %s: the lens's name_tree is\n\t%s\nwant the ordinary build's tree of its name\n\t%s", target, tree, want)
			}
			if text := treeText(t, tree); !strings.Contains(text, "$$") || !strings.Contains(text, "x+x+") {
				t.Errorf("GET %s: the lens's name_tree holds the text %q, want the formula's `$$` and its source as text", target, text)
			}
		}
	})
}

// The proposed nodes of an issue are each answered with the excerpt an edge at it shows, the head
// of the node's stored text: here a lens's verdict, a risk's heading and a paragraph of a document
// that calls a footnote its document defines outside the paragraph. Each excerpt carries its
// display tree when, and only when, the request holds `Dispatch-Trees: 1`, read in the mode of the
// node it was cut from, and the emitted document declares it. The paragraph's excerpt is a cut of
// its stored text, which holds no definition, and its tree holds the footnote reference right
// after the words before it, as the reference graph's read answers an edge's excerpt of the same
// block (TestTheReferencesReadCarriesTheFootnoteReferencesTheDocumentHolds).
func TestAProposedNodesExcerptCarriesItsTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	nodes := writeNodeModelNodes(t, rig)
	rig.writeState(graphstore.KindLens+"/"+nodes.lens.ID, graphstore.StateProposed)
	rig.writeState(graphstore.KindRisk+"/"+nodes.risk.ID, graphstore.StateProposed)
	const footnoted = "A proposed paragraph reads the note[^k1] too."
	notes := uploadIssueDocument(t, rig.handler, rig.issue, "notes.md", "Intro paragraph.\n\n"+footnoted+"\n\n"+footnoteDefinedOutside)
	footnotedID := blockIDsByText(t, rig.handler, notes.ID)[footnoted]
	if footnotedID == "" {
		t.Fatalf("the notes list no block of the paragraph %q", footnoted)
	}
	if stored := storedBlockText(t, rig.database, notes.ID, footnotedID); strings.Contains(stored, "]:") {
		t.Fatalf("the paragraph's stored text %q holds a footnote definition, want the call alone", stored)
	}
	paragraph := refs.BlockRef("dispatch://"+rig.issue+"/artifact/"+notes.Slug, footnotedID)
	rig.writeState(paragraph, graphstore.StateProposed)
	proposed := []string{nodes.lens.Address, nodes.risk.Address, paragraph}

	target := "/api/v1/issues/" + rig.issue + "/proposed"
	read := decodeBody[issueProposed](t, treesRequest(t, rig.handler, target, true))
	var answered []string
	for _, held := range read.Nodes {
		if !slices.Contains(proposed, held.Node.Ref) {
			continue
		}
		answered = append(answered, held.Node.Ref)
		if held.Excerpt == nil {
			t.Fatalf("GET %s answers %s with no excerpt", target, held.Node.Ref)
		}
		what := "GET " + target + ": the excerpt of " + held.Node.Ref
		if held.Node.Ref == paragraph {
			requireFootnotedTree(t, what, json.RawMessage(held.Excerpt.TextTree),
				&footnotedReference{label: "k1", follows: "A proposed paragraph reads the note"}, "A proposed paragraph reads the note", " too.")
			continue
		}
		requireTreeOf(t, what, json.RawMessage(held.Excerpt.TextTree), held.Excerpt.Text, graphTextMode(held.Node))
	}
	if slices.Sort(answered); !slices.Equal(answered, slices.Sorted(slices.Values(proposed))) {
		t.Errorf("GET %s answers the proposed nodes %v, want %v", target, answered, proposed)
	}
	requireNoTrees(t, "GET "+target, treesRequest(t, rig.handler, target, false))

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	requireTreeInAnswerSchema(t, document, "/api/v1/issues/{key}/proposed", "nodes.0.excerpt.text_tree")
}

// A proposed paragraph of a document is answered with the block's stored excerpt, a cut of its
// text at version 1, so the proposed read draws the excerpt in the grammar of version 1's renderer
// stamp, not in this build's input grammar, as the reference graph's read draws an edge's excerpt
// of the same block (TestAGraphReadDrawsADocumentBlocksExcerptsInTheGrammarOfTheirVersion): on a
// build that creates no math, the bytes `$x$` are a formula where a math renderer stamped the
// version and the text `$x$` where a base renderer did.
func TestTheProposedReadDrawsADocumentBlocksExcerptInTheGrammarOfItsVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "PMATH", "Proposed math", "An opening paragraph.\n")
	const paragraph = "Costs $x$ here."
	document := uploadIssueDocument(t, handler, issue.Key, "proposed-math.md", "Intro paragraph.\n\n"+paragraph+"\n")
	blockID := blockIDsByText(t, handler, document.ID)[paragraph]
	if blockID == "" {
		t.Fatalf("the document lists no block of the paragraph %q", paragraph)
	}
	block := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+document.Slug, blockID)
	if response := writeStateAs(t, handler, issue.Key, block, graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("write proposed on %s: status=%d body=%s", block, response.Code, response.Body.String())
	}
	target := "/api/v1/issues/" + issue.Key + "/proposed"
	for _, row := range []struct {
		name    string
		stamp   *int
		formula bool
	}{
		{"stamped MathRendererVersion", new(pmdoc.MathRendererVersion), true},
		{"stamped RendererVersion", new(pmdoc.RendererVersion), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stampVersion(t, database, document.ID, 1, row.stamp)
			response := treesRequest(t, handler, target, true)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			var excerpt *proposedExcerptRead
			for _, held := range decodeBody[issueProposed](t, response).Nodes {
				if held.Node.Ref == block {
					excerpt = held.Excerpt
				}
			}
			if excerpt == nil || !strings.Contains(excerpt.Text, paragraph) || excerpt.TextTree == nil {
				t.Fatalf("GET %s answers %s with the excerpt %+v, want the paragraph's stored excerpt %q with its tree: %s",
					target, block, excerpt, paragraph, response.Body.String())
			}
			requireDollarTree(t, json.RawMessage(excerpt.TextTree), row.formula)
		})
	}
}

// The lens catalogue the block schema read answers holds stored texts: each kind's words, and each
// of its sources' standard and reference, the texts of a constraint of the catalogue. Each carries
// its display tree when, and only when, the request holds `Dispatch-Trees: 1`, and the emitted
// document declares it.
func TestTheLensCataloguesTextsCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const target = "/api/v1/schema/blocks"
	read := decodeBody[blockSchemaRead](t, treesRequest(t, handler, target, true))
	if len(read.LensKinds) == 0 {
		t.Fatalf("GET %s answers no lens kind, so the read proves nothing", target)
	}
	for _, kind := range read.LensKinds {
		requireTreeOf(t, "the words of the lens kind "+kind.ID, json.RawMessage(kind.WordsTree), kind.Words, pmdoc.DisplayLatest)
		for _, source := range kind.Sources {
			requireTreeOf(t, "the standard of "+source.Ref, json.RawMessage(source.StandardTree), source.Standard, pmdoc.DisplayLatest)
			requireTreeOf(t, "the reference of "+source.Ref, json.RawMessage(source.ReferenceTree), source.Reference, pmdoc.DisplayLatest)
		}
	}
	requireNoTrees(t, "GET "+target, treesRequest(t, handler, target, false))

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, path := range []string{"lens_kinds.0.words_tree", "lens_kinds.0.sources.0.standard_tree", "lens_kinds.0.sources.0.reference_tree"} {
		requireTreeInAnswerSchema(t, document, target, path)
	}
}

// A run of the command bar is an interaction node whose text is the words of its question. The
// POST of either version answers those words beside their display tree when, and only when, the
// request holds `Dispatch-Trees: 1`, and stores the tree behind its commit either way.
func TestAGoingQuestionsWordsCarryTheirTreeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, route := range []string{"/api/v1/going/requests", "/api/v2/going-requests"} {
		asked := "Which **risk** comes first at " + route + "?"
		answer := postTrees(t, handler, route, map[string]any{"words": asked}, true, http.StatusCreated)
		requireTextTrees(t, "POST "+route, answer, "", []writtenText{{"words", asked}}, nil)
		unasked := "And *which* comes next at " + route + "?"
		requireNoTrees(t, "POST "+route, postTrees(t, handler, route, map[string]any{"words": unasked}, false, http.StatusCreated))
		for _, words := range []string{asked, unasked} {
			requireStoredTree(t, database, "the words of a question asked at "+route, words)
		}
	}
}
