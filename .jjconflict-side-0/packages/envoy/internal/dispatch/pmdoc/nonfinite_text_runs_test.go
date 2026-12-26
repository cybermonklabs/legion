package pmdoc

import (
	"bytes"
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAdjacentNaNTextRunsReadAlikeAndWriteNothing(t *testing.T) {
	t.Parallel()
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	paragraph := crdt.NewYXmlElement("paragraph")
	text := crdt.NewYXmlText()
	doc.Transact(func(txn *crdt.Transaction) {
		frag.InsertElement(txn, 0, paragraph)
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, "a", crdt.Attributes{"strong": map[string]any{"number": math.NaN()}})
		text.Insert(txn, 1, "b", crdt.Attributes{"strong": map[string]any{"number": math.NaN()}})
	})

	outside, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	if runs := outside.Children[0].Children; len(runs) != 2 || runs[0].Text != "a" || runs[1].Text != "b" {
		t.Fatalf("Read did not split the two NaN format ranges:\n%s", readerDump(outside))
	}
	want := readerDump(outside)

	t.Run("readers", func(t *testing.T) {
		unshared, err := ReadUnshared(frag)
		if err != nil {
			t.Fatal(err)
		}
		if got := readerDump(unshared.Node()); got != want {
			t.Errorf("ReadUnshared returned:\n%s\nRead returned:\n%s", got, want)
		}
		var inside *Node
		doc.Transact(func(txn *crdt.Transaction) { inside, err = ReadInTransaction(txn, frag) })
		if err != nil {
			t.Fatal(err)
		}
		if got := readerDump(inside); got != want {
			t.Errorf("ReadInTransaction returned:\n%s\nRead returned:\n%s", got, want)
		}
	})
	t.Run("unchanged-write", func(t *testing.T) {
		before := crdt.EncodeStateAsUpdateV1(doc, nil)
		writeUpdate(t, doc, frag, outside)
		if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
			t.Error("Update of the unchanged tree changed the Yjs document")
		}
	})
}
