package pmdoc

import (
	"errors"
	"slices"
	"testing"
)

func TestMovingTheLeadingMarkKeepsEveryBlockAndLeavesTheInputAlone(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{false, true} {
		doc := &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")}}
		moved, anchor, after := 1, 0, false
		if first {
			doc.Children[0].Children[0].Text = "\ufeffFirst."
			doc.Children[1].Children[0].Text = "Second."
			moved, anchor, after = 0, 1, true
		}
		for index, id := range []string{"first", "second", "third"} {
			doc.Children[index].SetID(id)
		}
		valid, err := ValidateDocument(doc, "test")
		if err != nil {
			t.Fatal(err)
		}
		before := cloneNode(doc)
		out, err := valid.MoveBlock(doc.Children[moved].ID(), idRange(t, doc, doc.Children[anchor].ID()), after)
		if err != nil {
			t.Fatal(err)
		}
		if !doc.EqualWithBlockIDs(before) {
			t.Fatal("moving a block holding the leading mark changed the input")
		}
		if !slices.Equal(out.Children, []*Node{doc.Children[1], doc.Children[0], doc.Children[2]}) {
			t.Fatal("the move did not keep the three original block nodes in their new order")
		}
	}
}

func TestCopiedOperationPathsOwnTheirMutableAttributes(t *testing.T) {
	t.Parallel()
	doc, err := Parse("| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n\n:::callout{#c1 kind=\"note\" title=\"Held\"}\nBody.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	cell := doc.Children[0].Children[1].Children[0]
	attrs := attrsOf[TableCellAttrs](cell.Attrs.Core)
	attrs.Colwidth = Some([]float64{80})
	cell.Attrs.Core = attrs
	cell.Attrs.carried = map[string]any{"extension": "held"}
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	before := cloneNode(doc)
	out, err := valid.DeleteTableRow(doc.Children[0].ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	promoted := out.Children[0].Children[0].Children[0]
	widths := attrsOf[TableCellAttrs](promoted.Attrs.Core).Colwidth.Value()
	widths[0] = 120
	promoted.Attrs.carried["extension"] = "changed"
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("the promoted header cell aliases the original cell's widths or carried attributes")
	}
	if out.Children[1] != doc.Children[1] {
		t.Fatal("header promotion copied the unrelated callout")
	}
	out, err = SetBlockAttributes(doc, "c1", map[string]any{"title": "New"})
	if err != nil {
		t.Fatal(err)
	}
	out.Children[1].Attrs.Block["kind"] = "warning"
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("the patched typed block aliases the original block's attribute map")
	}
}

func TestPlainTransformsKeepTheirWholeDocumentStandInRefusal(t *testing.T) {
	t.Parallel()
	whole, err := Parse(pathCopyFixture)
	if err != nil {
		t.Fatal(err)
	}
	titleAt, taskAt := quoteRange(t, whole, "Title").From, quoteRange(t, whole, "one").From
	for _, test := range []struct {
		name string
		run  func(*Node) (*Node, error)
	}{
		{"retype", func(doc *Node) (*Node, error) {
			return RetypeBlock(doc, whole.Children[1].ID(), "callout", map[string]any{"kind": "note"})
		}},
		{"attributes", func(doc *Node) (*Node, error) { return SetBlockAttributes(doc, "c1", map[string]any{"title": "New"}) }},
		{"body", func(doc *Node) (*Node, error) { return SetBlockBody(doc, "c1", []*Node{paragraph("New.")}, nil) }},
		{"heading", func(doc *Node) (*Node, error) { return SetHeadingLevel(doc, titleAt, 2) }},
		{"task", func(doc *Node) (*Node, error) { return SetTaskChecked(doc, taskAt, true) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseValidationDocument(t, whole, 0, 1, 2, 3, 4, 5)
			if out, err := test.run(sparse.node()); out != nil || !errors.Is(err, ErrStandIn) {
				t.Fatalf("the plain transform answered %v, %v; want no result and ErrStandIn", out, err)
			}
		})
	}
}

//nolint:paralleltest // It installs a staged type for all operation arms.
func TestSparseTransformsReadStagedElementsFromTheirLayout(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	whole, err := Parse("Target.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n\n:::future{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout := measuredReadbackLayout(t, whole)
	for _, held := range []bool{true, false} {
		for _, test := range []struct {
			name string
			run  sparseOperation
		}{
			{"insert", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				boundary, err := valid.BlockBoundary(idRange(t, whole, whole.Children[0].ID()), true)
				if err != nil {
					return nil, err
				}
				return valid.InsertAt(boundary, &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}})
			}},
			{"point splice", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				at := nodeSize(whole.Children[0])
				return valid.Splice(Range{From: at, To: at}, &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}})
			}},
			{"retype", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				return valid.RetypeBlock(whole.Children[0].ID(), "future", nil)
			}},
			{"insert into", func(t *testing.T, whole *Node, valid ValidSparseDocument) (*SparseDocument, error) {
				out, _, err := valid.InsertInto("c1", func(string) (*Node, error) {
					return &Node{Type: "doc", Children: []*Node{{Type: "future", Attrs: Attrs{BlockID: Some("new")}, Children: []*Node{paragraph("Added.")}}}}, nil
				})
				return out, err
			}},
		} {
			sparse := sparseValidationDocument(t, whole, 0, 1)
			if !held {
				sparse = sparse.derived(&Node{Type: "doc", Children: slices.Clone(sparse.node().Children[:2])})
			}
			valid, err := layout.ValidateSparseDocument(sparse, "test")
			if err != nil {
				t.Fatal(err)
			}
			before := cloneNode(sparse.node())
			out, err := test.run(t, whole, valid)
			if (err == nil) != held || err != nil && !errors.Is(err, ErrSchema) {
				t.Fatalf("%s with staged holder present=%t answered %v; want accepted=%t", test.name, held, err, held)
			}
			if held && out == nil {
				t.Fatalf("%s accepted without a document", test.name)
			}
			if !sparse.node().EqualWithBlockIDs(before) {
				t.Fatalf("%s changed the sparse input", test.name)
			}
		}
	}
}
