package pmdoc

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// nonfiniteNumberDoc is a live document of one ordered list, or one table, whose order or body
// cell colspan a Yjs peer wrote as value. Both lib0 and ygo write NaN as float64 (tag 123) and
// infinities as float32 (tag 124). The browser editor writes each as null in JSON.
func nonfiniteNumberDoc(t *testing.T, attribute string, value float64) (*crdt.Doc, *crdt.YXmlFragment) {
	t.Helper()
	paragraph := func(text string) *crdt.YXmlElement {
		p := crdt.NewYXmlElement("paragraph")
		run := crdt.NewYXmlText()
		run.Insert(nil, 0, text, nil)
		p.InsertText(nil, 0, run)
		return p
	}
	var top *crdt.YXmlElement
	switch attribute {
	case "order":
		top = crdt.NewYXmlElement("ordered_list")
		top.SetAttributeValue(nil, BlockIDAttr, "list")
		top.SetAttributeValue(nil, "order", value)
		item := crdt.NewYXmlElement("list_item")
		item.SetAttributeValue(nil, BlockIDAttr, "item")
		item.InsertElement(nil, 0, paragraph("a"))
		top.InsertElement(nil, 0, item)
	case "colspan":
		top = crdt.NewYXmlElement("table")
		top.SetAttributeValue(nil, BlockIDAttr, "table")
		for i, kind := range []struct{ row, cell string }{{"table_header_row", "table_header"}, {"table_row", "table_cell"}} {
			row := crdt.NewYXmlElement(kind.row)
			cell := crdt.NewYXmlElement(kind.cell)
			if i == 1 {
				cell.SetAttributeValue(nil, "colspan", value)
			}
			cell.InsertElement(nil, 0, paragraph("c"))
			row.InsertElement(nil, 0, cell)
			top.InsertElement(nil, i, row)
		}
	default:
		t.Fatalf("no document for attribute %q", attribute)
	}
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, top) })
	return doc, frag
}

// A Yjs peer can write NaN, +Inf or -Inf into a core number. The document must still have an edit
// token and a JSON encoding, since a conditional edit and an upload name the token: each JSON
// encoding writes such a value as null, as the browser's JSON.stringify does. And a write of the
// unchanged tree must write nothing, though NaN is not equal to itself, or every settlement of the
// room adds an update. The value itself stays in the tree and in Yjs as the peer wrote it.
func TestANonfiniteCoreNumberKeepsTheTokenAndWritesNothingAgain(t *testing.T) {
	t.Parallel()
	for _, attribute := range []string{"order", "colspan"} {
		for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			t.Run(fmt.Sprintf("%s=%v", attribute, value), func(t *testing.T) {
				doc, frag := nonfiniteNumberDoc(t, attribute, value)
				tree, err := Read(frag)
				if err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				var spans []TokenSpan
				token, err := EncodeTokenJSON(tree, &spans)
				if err != nil {
					t.Errorf("EncodeTokenJSON: %v; want a token, with the %s written as null", err, attribute)
				} else if !json.Valid(token) {
					t.Errorf("EncodeTokenJSON wrote %q, which is not JSON", token)
				}
				if encoded, err := tree.JSON(); err != nil {
					t.Errorf("Node.JSON: %v; want the %s written as null", err, attribute)
				} else if !json.Valid(encoded) {
					t.Errorf("Node.JSON wrote %q, which is not JSON", encoded)
				}
				before := crdt.EncodeStateAsUpdateV1(doc, nil)
				var updateErr error
				doc.Transact(func(txn *crdt.Transaction) { updateErr = Update(txn, frag, tree) })
				if updateErr != nil {
					t.Fatalf("Update with the tree it read: %v", updateErr)
				}
				if after := crdt.EncodeStateAsUpdateV1(doc, nil); string(after) != string(before) {
					t.Errorf("Update with the unchanged tree wrote %d bytes of updates; want none", len(after)-len(before))
				}
			})
		}
	}
}
