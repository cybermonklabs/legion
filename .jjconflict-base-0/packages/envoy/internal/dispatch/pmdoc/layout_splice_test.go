package pmdoc

import (
	"reflect"
	"slices"
	"testing"
)

func TestSpliceTakesTheAllowedStructuralChanges(t *testing.T) {
	t.Parallel()
	definition := footnoteDefinition("n", paragraph("note"))
	for _, row := range []struct {
		name   string
		doc    *Node
		change func(*Node) blockChange
	}{
		{"leading mark becomes first", &Node{Type: "doc", Children: []*Node{paragraph("intro"), paragraph("\ufeffkept"), paragraph("last")}}, func(doc *Node) blockChange { return newBlockChanger(doc, "deleted", "first deleted").remove().done() }},
		{"leading mark stops being first", &Node{Type: "doc", Children: []*Node{paragraph("\ufeffkept"), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(paragraph("intro")).done()
		}},
		{"definition text changes", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "definition changed").keep(1).replace(footnoteDefinition("n", paragraph("longer note"))).done()
		}},
		{"duplicate definition inserted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "duplicate inserted").keep(2).insert(footnoteDefinition("n", paragraph("another note"))).done()
		}},
		{"duplicate definition deleted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, footnoteDefinition("n", paragraph("another note")), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "duplicate deleted").keep(2).remove().done()
		}},
		{"marker class changes", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("one"))), paragraph("between"), bulletList(false, listItem(false, paragraph("two")))}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "paragraph emptied").keep(1).replace(paragraph("")).done()
		}},
		{"charged table deleted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "table deleted").keep(1).remove().done()
		}},
		{"charged table replaced", &Node{Type: "doc", Children: []*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "table replaced").keep(1).replace(spliceSpanTable()).done()
		}},
		{"charged table inserted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "table inserted").keep(1).insert(spliceSpanTable()).done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, offsets, layout, err := RenderWithLayout(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			change := row.change(row.doc)
			if !assertSpliceIsWhole(t, row.name, markdown, offsets, layout, change.next, change.runs) {
				t.Fatal("allowed change declined")
			}
		})
	}
}

func spliceSpanTable() *Node {
	cell := func(kind, value string, columns float64) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(columns), Colwidth: Null[[]float64](), Rowspan: Some(1.0)}}, Children: []*Node{paragraph(value)}}
	}
	return &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{cell("table_header", "a", 1), cell("table_header", "b", 1)}},
		{Type: "table_row", Children: []*Node{cell("table_cell", "c", 2)}},
	}}
}

func TestSpliceReclassifiesTheVerbatimPredecessor(t *testing.T) {
	t.Parallel()
	caller := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "A call of [x] beside "}, spliceHTML("<span>"), {Type: "text", Text: " after."}}}
	plain := paragraph("last")
	definition := &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\n[x]: https://example.com\n---"}}}
	before := &Node{Type: "doc", Children: []*Node{paragraph("intro"), caller, plain}}
	for _, row := range []struct {
		name   string
		doc    *Node
		change blockChange
		marked bool
	}{
		{"replaced follower", before, newBlockChanger(before, "changed", "replace").keep(2).replace(definition).done(), true},
		{"inserted follower", before, newBlockChanger(before, "inserted", "insert").keep(2).insert(definition).done(), true},
	} {
		t.Run(row.name, func(t *testing.T) { assertPredecessorFlag(t, row.doc, row.change, row.marked) })
	}
	withDefinition := &Node{Type: "doc", Children: []*Node{paragraph("intro"), caller, definition, plain}}
	assertPredecessorFlag(t, withDefinition, newBlockChanger(withDefinition, "deleted", "delete").keep(2).remove().done(), false)
}

func assertPredecessorFlag(t *testing.T, doc *Node, change blockChange, marked bool) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, _, next, ok := layout.Splice(markdown, offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
	if !ok {
		t.Fatal("room splice declined")
	}
	want, _, whole, err := RenderWithLayout(change.next)
	if err != nil || got != want || !sameSpliceStructure(next, whole) {
		t.Fatalf("splice differs from whole: %v", err)
	}
	if flagged := next.flags[1]&blockVerbatimText != 0; flagged != marked {
		t.Fatalf("predecessor flagged %t, want %t", flagged, marked)
	}
}

func spliceHTML(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

func sameSpliceStructure(a, b *Layout) bool {
	return slices.Equal(a.ends, b.ends) && slices.Equal(a.flags, b.flags) && a.spanCells == b.spanCells && a.incremental == b.incremental &&
		reflect.DeepEqual(a.labels, b.labels) && reflect.DeepEqual(a.sources, b.sources) && a.folded == b.folded && slices.Equal(a.marked, b.marked)
}
