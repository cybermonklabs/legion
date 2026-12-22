package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The api callers of pmdoc's renderer (docs' rendererCallerTable) each read a stored text holding
// the titled paragraph (pmdoctest.TitledParagraph), whose title markdown spells only with
// character references.

// The results and coverage reads hand a typed block that the document's read gives no text for its
// own content (blockContent), rendered from the parse of the document's rendering: a crafted
// paragraph in it is answered as stored.
func TestATypedBlocksOwnContentReadsBackAsItsCraftedParagraph(t *testing.T) {
	t.Parallel()
	markdown := ":::requirement{#r1}\n" + pmdoctest.TitledParagraph + "\n:::\n"
	var contents []string
	tree, err := parseTypedBlocks("artifact-1", "requirement", markdown)
	if err != nil {
		t.Fatal(err)
	}
	visitTypedBlocks(tree, "requirement", nil, true, func(_ *pmdoc.Node, _ string, tree typedBlockTree) {
		contents = append(contents, tree.markdown)
	})
	if len(contents) != 1 || contents[0] != pmdoctest.TitledParagraph+"\n" {
		t.Fatalf("the requirement's own content is %q, want the paragraph as stored, %q", contents, pmdoctest.TitledParagraph+"\n")
	}
	pmdoctest.RequireReadsBackAs(t, "requirement's own content", contents[0], pmdoctest.TitledParagraphTree())
}

// The footnotes read ranges a block nested in a container only where the parse of the version
// renders back to its bytes (nestedBlocks): a crafted paragraph in a quote, as a write stores it,
// its title's second line a lazy line of the quote, is ranged at the bytes the version stores for
// it.
func TestTheFootnotesReadRangesACraftedParagraphInAQuote(t *testing.T) {
	t.Parallel()
	const paragraph = pmdoctest.RespelledTitledParagraph
	markdown := "> " + paragraph + "\n"
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	pmdoctest.RequireReadsBackAs(t, "quoted version", markdown, &pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{pmdoctest.TitledParagraphTree()}})
	nested := nestedBlocks(markdown, tree)
	if len(nested) != 1 || markdown[nested[0][0]:nested[0][1]] != paragraph {
		t.Fatalf("the footnotes read ranges %v of %q, want the quoted paragraph's bytes %q", nested, markdown, paragraph)
	}
}

// The changes read cuts a version's ask blocks out of its parse and renders what is left
// (readCutVersion): a crafted paragraph beside the ask is answered as the version stores it.
func TestTheChangesReadCutsAVersionHoldingACraftedParagraphAsItIsStored(t *testing.T) {
	t.Parallel()
	const kept = "Plan.\n\n" + pmdoctest.TitledParagraph + "\n"
	cut, err := readCutVersion(versions.Stored{Text: kept + "\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cut.text != kept {
		t.Fatalf("the cut of the version is %q, want the text beside the ask as stored, %q", cut.text, kept)
	}
	lead := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Plan."}}}
	pmdoctest.RequireReadsBackAs(t, "cut of the version", cut.text, lead, pmdoctest.TitledParagraphTree())
}

// The duplicates gate compares a new spec as the store would hold it (storedMarkdown): a spec
// holding a crafted paragraph is held as written, as its seed stores it.
func TestTheDuplicatesGateHoldsACraftedSpecAsItsSeedStoresIt(t *testing.T) {
	t.Parallel()
	spec := pmdoctest.TitledParagraph + "\n"
	stored := storedMarkdown(spec)
	if stored != spec {
		t.Fatalf("the gate holds the spec as %q, want it as written, %q", stored, spec)
	}
	pmdoctest.RequireReadsBackAs(t, "gate's stored spec", stored, pmdoctest.TitledParagraphTree())
}
