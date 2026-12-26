package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// craftedCheck is a check block whose body is the titled paragraph, as a Verification version
// stores it.
const craftedCheck = `:::check{#k1 run="go test ./..." when="before_merge"}` + "\n" + pmdoctest.TitledParagraph + "\n:::"

// An approved Verification version's checks are stamped with the digest of each check's text in
// the version's parse (stampChecksFromStoredVersion): a check holding a crafted paragraph is
// stamped with the digest of its stored bytes.
func TestAnApprovedChecksDigestIsOfItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.ParseRendering(craftedCheck + "\n")
	if err != nil {
		t.Fatal(err)
	}
	checks := []displaymodel.CheckBlock{{BlockID: "k1"}}
	if err := stampChecksFromStoredVersion(tree, checks, 3); err != nil {
		t.Fatal(err)
	}
	if want := refs.BlockTextSum(craftedCheck); checks[0].Version != 3 || checks[0].SHA256 != want {
		t.Fatalf("the check is stamped version %d digest %s, want version 3 and the digest of its stored bytes, %s", checks[0].Version, checks[0].SHA256, want)
	}
}

// A result's check words with no recorded text are read from the Verification version the result
// names (checkWordsMemo.recordedCheckText): a check holding a crafted paragraph is answered as that
// version stores it, so its digest matches the one the result recorded.
func TestARecordedChecksWordsAreItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	var memo checkWordsMemo
	text, err := memo.recordedCheckText(t.Context(), craftedVersionQueryer{}, "a", "k1", 3, refs.BlockTextSum(craftedCheck))
	if err != nil {
		t.Fatal(err)
	}
	if text != craftedCheck {
		t.Fatalf("the check's recorded words are %q, want its stored bytes, %q", text, craftedCheck)
	}
}

// craftedVersionQueryer answers a document that records no block text and whose version 3 stores
// craftedCheck.
type craftedVersionQueryer struct{}

func (craftedVersionQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected row-set query")
}

func (craftedVersionQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	return checkWordsRow(func(dest ...any) error {
		if _, recorded := args[1].(string); recorded {
			*dest[0].(*string) = ""
			return nil
		}
		stored := craftedCheck + "\n"
		*dest[0].(**string) = &stored
		*dest[1].(*int) = pmdoc.SchemaVersion()
		*dest[2].(*bool) = false
		return nil
	})
}
