package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The api callers of pmdoc's renderer (docs' rendererCallerTable) each read a stored text holding a
// crafted paragraph: a link whose title holds a blank line, which markdown spells only with
// character references. A read that renders the text's parse again at its first choice, or as the
// release before wrote it (pmdoc.BaseBytes), writes the title's line feeds raw, and the blank line
// then ends the paragraph, so its answer reads back as another tree.

// craftedParagraph is the crafted paragraph as a write stores it, at a rung its writer lists.
const craftedParagraph = "see [x](https://u.test \"a&#10;&#10;b\")"

// craftedParagraphTree is the tree craftedParagraph is written from.
func craftedParagraphTree() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some("a\n\nb")}}}}},
	}}
}

// requireReadsBackAs fails unless markdown, a read's answer, parses as stored text to a document
// of blocks.
func requireReadsBackAs(t *testing.T, read, markdown string, blocks ...*pmdoc.Node) {
	t.Helper()
	back, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("the %s answers %q, which does not parse: %v", read, markdown, err)
	}
	if want := (&pmdoc.Node{Type: "doc", Children: blocks}); !back.Equal(want) {
		got, _ := back.JSON()
		written, _ := want.JSON()
		t.Fatalf("the %s answers %q, which reads back as %s, want the tree written, %s", read, markdown, got, written)
	}
}

// The results and coverage reads hand a typed block that the document's read gives no text for its
// own content (blockContent), rendered from the parse of the document's rendering: a crafted
// paragraph in it is answered as stored.
func TestATypedBlocksOwnContentReadsBackAsItsCraftedParagraph(t *testing.T) {
	t.Parallel()
	markdown := ":::requirement{#r1}\n" + craftedParagraph + "\n:::\n"
	var contents []string
	if err := visitTypedBlocks("artifact-1", "requirement", markdown, nil, true, func(_ *pmdoc.Node, _ string, tree typedBlockTree) {
		contents = append(contents, tree.markdown)
	}); err != nil {
		t.Fatal(err)
	}
	if len(contents) != 1 || contents[0] != craftedParagraph+"\n" {
		t.Fatalf("the requirement's own content is %q, want the paragraph as stored, %q", contents, craftedParagraph+"\n")
	}
	requireReadsBackAs(t, "requirement's own content", contents[0], craftedParagraphTree())
}

// The footnotes read ranges a block nested in a container only where the parse of the version
// renders back to its bytes (nestedBlocks): a crafted paragraph in a quote, as a write stores it,
// its title's second line a lazy line of the quote, is ranged at the bytes the version stores for
// it.
func TestTheFootnotesReadRangesACraftedParagraphInAQuote(t *testing.T) {
	t.Parallel()
	const paragraph = "see [x](https://u.test \"a\n&#10;b\")"
	markdown := "> " + paragraph + "\n"
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	requireReadsBackAs(t, "quoted version", markdown, &pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{craftedParagraphTree()}})
	nested := nestedBlocks(markdown, tree)
	if len(nested) != 1 || markdown[nested[0][0]:nested[0][1]] != paragraph {
		t.Fatalf("the footnotes read ranges %v of %q, want the quoted paragraph's bytes %q", nested, markdown, paragraph)
	}
}

// The changes read cuts a version's ask blocks out of its parse and renders what is left
// (readCutVersion): a crafted paragraph beside the ask is answered as the version stores it.
func TestTheChangesReadCutsAVersionHoldingACraftedParagraphAsItIsStored(t *testing.T) {
	t.Parallel()
	const kept = "Plan.\n\n" + craftedParagraph + "\n"
	cut, err := readCutVersion(kept+"\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cut.text != kept {
		t.Fatalf("the cut of the version is %q, want the text beside the ask as stored, %q", cut.text, kept)
	}
	lead := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Plan."}}}
	requireReadsBackAs(t, "cut of the version", cut.text, lead, craftedParagraphTree())
}

// The duplicates gate compares a new spec as the store would hold it (storedMarkdown): a spec
// holding a crafted paragraph is held as written, as its seed stores it.
func TestTheDuplicatesGateHoldsACraftedSpecAsItsSeedStoresIt(t *testing.T) {
	t.Parallel()
	spec := craftedParagraph + "\n"
	stored := storedMarkdown(spec)
	if stored != spec {
		t.Fatalf("the gate holds the spec as %q, want it as written, %q", stored, spec)
	}
	requireReadsBackAs(t, "gate's stored spec", stored, craftedParagraphTree())
}
