package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ReadInView reads, inside a document's apply check, the tree ReadForRendering reads once the
// apply has finished: the check runs under the document's write lock, where ReadForRendering's
// ToDelta would deadlock, and the view's reads see the texts the apply has just edited. The apply
// runs on a goroutine of its own and the test waits for it through the shared wait
// (testwait.Receive), so a read that deadlocks fails the test by name rather than hanging it.
func TestReadInViewReadsWhatTheRemoteApplyLeavesInsideTheApplyCheck(t *testing.T) {
	t.Parallel()
	tree, err := Parse("first paragraph\n\nsecond paragraph\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	base, _ := writeTree(t, tree, crdt.WithClientID(1))
	state := crdt.EncodeStateAsUpdateV1(base, nil)

	// The edit is another client's, typed into both paragraphs' texts as a browser types: plain
	// text at the end of the first, and text under a mark at the start of the second.
	writer := crdt.New(crdt.WithClientID(2))
	if err := crdt.ApplyUpdateV1(writer, state, nil); err != nil {
		t.Fatalf("the writer refused the document: %v", err)
	}
	written := writer.GetXmlFragment("prosemirror")
	first, second := paragraphText(t, written, 0), paragraphText(t, written, 1)
	since := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) {
		first.Insert(txn, first.Len(), " edited", nil)
		second.Insert(txn, 0, "strongly ", crdt.Attributes{"strong": map[string]any{}})
	})
	edit := crdt.EncodeStateAsUpdateV1(writer, since)

	// The reader resolves its fragment's handle before the check, since a view resolves no name,
	// and sets the check once it holds the document, so only the edit is checked.
	reader := crdt.New(crdt.WithClientID(3))
	if err := crdt.ApplyUpdateV1(reader, state, nil); err != nil {
		t.Fatalf("the reader refused the document: %v", err)
	}
	frag := reader.GetXmlFragment("prosemirror")
	// The check renders each tree it reads and drops it, as ReadInView's caller must, and keeps
	// what it read; the apply's return orders these writes before the test reads them.
	var inView []string
	var inViewErr error
	reader.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		read, err := ReadInView(view, frag)
		if err != nil {
			inViewErr = err
			return nil
		}
		inView = append(inView, readerDump(read))
		return nil
	})
	applied := make(chan error, 1)
	go func() { applied <- crdt.ApplyUpdateV1(reader, edit, nil) }()
	if err := testwait.Receive(t, "the remote apply whose check reads the fragment through ReadInView", applied); err != nil {
		t.Fatalf("the reader refused the edit: %v", err)
	}
	if inViewErr != nil {
		t.Fatalf("ReadInView in the apply check: %v", inViewErr)
	}
	if len(inView) != 1 {
		t.Fatalf("the apply check ran %d times, want once, on the edit", len(inView))
	}

	settled, err := ReadForRendering(frag)
	if err != nil {
		t.Fatalf("read the document once the apply has finished: %v", err)
	}
	want := readerDump(settled)
	if !strings.Contains(want, "first paragraph edited") || !strings.Contains(want, "strongly ") {
		t.Fatalf("the edit did not land in the document the apply left:\n%s", want)
	}
	if inView[0] != want {
		t.Fatalf("ReadInView in the apply check read:\n%s\nReadForRendering once the apply finished read:\n%s", inView[0], want)
	}
}

// paragraphText is the text of the paragraph at index in frag, a document Update wrote, whose
// paragraphs each hold one Y text.
func paragraphText(t *testing.T, frag *crdt.YXmlFragment, index int) *crdt.YXmlText {
	t.Helper()
	paragraph, ok := frag.Children()[index].(*crdt.YXmlElement)
	if !ok || paragraph.NodeName != "paragraph" {
		t.Fatalf("the document's block %d is %#v, want a paragraph", index, frag.Children()[index])
	}
	text, ok := paragraph.Children()[0].(*crdt.YXmlText)
	if !ok {
		t.Fatalf("paragraph %d holds %#v, want its text", index, paragraph.Children()[0])
	}
	return text
}

// viewReads is what the reads inside a view made of a document's fragment: each top-level block
// as ReadBlockForRenderingInView read it, with its refusal, and the whole tree as ReadOwnedInView
// read it, not validated.
type viewReads struct {
	blocks    []*Node
	blockErrs []error
	owned     *Node
	ownedErr  error
}

// readInACommitNote is what the reads inside a view make of frag, doc's fragment, read by doc's
// commit note on a commit that writes commit into probe, a map of doc outside the fragment. The note
// runs under the document's write lock, where a read that takes the lock deadlocks, so the commit
// runs on a goroutine of its own and the test waits for it through the shared wait
// (testwait.Receive): a read that takes the lock fails the test by name rather than hanging it.
func readInACommitNote(t *testing.T, doc *crdt.Doc, frag *crdt.YXmlFragment, probe *crdt.YMap, commit int) viewReads {
	t.Helper()
	var reads viewReads
	notes := 0
	doc.SetCommitNote(func(_ *crdt.Transaction, view *crdt.ApplyView) any {
		notes++
		for _, child := range view.XMLChildren(frag) {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				reads.blocks = append(reads.blocks, nil)
				reads.blockErrs = append(reads.blockErrs, fmt.Errorf("a top-level %T", child))
				continue
			}
			block, err := ReadBlockForRenderingInView(view, element)
			reads.blocks = append(reads.blocks, block)
			reads.blockErrs = append(reads.blockErrs, err)
		}
		reads.owned, reads.ownedErr = ReadOwnedInView(view, frag)
		return nil
	})
	committed := make(chan struct{})
	go func() {
		defer close(committed)
		doc.Transact(func(txn *crdt.Transaction) { probe.Set(txn, "commit", float64(commit)) })
	}()
	testwait.Receive(t, "the commit whose note reads the document through its view", committed)
	doc.SetCommitNote(nil)
	if notes != 1 {
		t.Fatalf("the commit note ran %d times, want once", notes)
	}
	return reads
}

// refusalsDiffer is how got differs from want, the refusals of a read inside a view and of the
// locking read it stands for, or "" where it does not: both none, or both ErrSchema alike and
// ErrUnknownElement alike, with one message.
func refusalsDiffer(got, want error) string {
	switch {
	case got == nil && want == nil:
		return ""
	case got == nil || want == nil:
		return fmt.Sprintf("in the view: %v; the locking read: %v", got, want)
	case errors.Is(got, ErrSchema) != errors.Is(want, ErrSchema) || errors.Is(got, ErrUnknownElement) != errors.Is(want, ErrUnknownElement):
		return fmt.Sprintf("in the view: %v (ErrSchema %t, ErrUnknownElement %t); the locking read: %v (ErrSchema %t, ErrUnknownElement %t)",
			got, errors.Is(got, ErrSchema), errors.Is(got, ErrUnknownElement), want, errors.Is(want, ErrSchema), errors.Is(want, ErrUnknownElement))
	case got.Error() != want.Error():
		return fmt.Sprintf("in the view: %v; the locking read: %v", got, want)
	}
	return ""
}

// scribble writes into every map and slice tree holds in its nodes' and its marks' attributes -
// the values each carries (Attrs.carried, MarkAttrs.carried), a typed block's values (Attrs.Block)
// and a table cell's column widths - and into its texts, and reports how many maps and slices it
// wrote that a read without ownedValue's copy can share with the document: those in an attribute's
// value. A node's own carried and block value maps are the read's (GetAttributeValues makes them,
// and a mark's are made by the decode), so their entries are written too.
func scribble(tree *Node) int {
	shared := 0
	var value func(v any)
	value = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, item := range v {
				value(item)
				v[key] = "scribbled"
			}
			v["scribbled"] = true
			shared++
		case []any:
			for index, item := range v {
				value(item)
				v[index] = "scribbled"
			}
			shared++
		case []string:
			for index := range v {
				v[index] = "scribbled"
			}
			shared++
		}
	}
	values := func(m map[string]any) {
		for key, item := range m {
			value(item)
			m[key] = "scribbled"
		}
	}
	var node func(n *Node)
	node = func(n *Node) {
		values(n.Attrs.carried)
		values(n.Attrs.Block)
		if cell, ok := n.Attrs.Core.(TableCellAttrs); ok {
			if widths := cell.Colwidth.Value(); len(widths) > 0 {
				for index := range widths {
					widths[index] = -1
				}
				shared++
			}
		}
		for _, mark := range n.Marks {
			values(mark.Attrs.carried)
		}
		if n.Text != "" {
			n.Text = "scribbled"
		}
		for _, child := range n.Children {
			node(child)
		}
	}
	node(tree)
	return shared
}

// TestReadsInAViewEqualTheLockingReads holds the reads inside a view of a document's lock to the
// locking reads they stand for, over every document of testdata/corpus, written by Update, and two
// documents the read refuses: one outside the schema and one holding an element this build cannot
// read. Inside a commit note, under the document's write lock (readInACommitNote),
// ReadBlockForRenderingInView reads each top-level block as ReadBlockForRendering reads it once the
// commit has returned, and ReadOwnedInView, validated by ValidateReadDocument after the commit,
// reads what Read reads, trees and refusals alike (refusalsDiffer). A write into every map and
// slice of the owned tree (scribble) leaves a second read inside a view, and Read, as the first
// read was; the control at the end shows the same writes reach the document through a tree read
// without the copy.
// A native []string in an unencoded document also stays private to its owned read when the
// document's retained list is changed later.
func TestReadsInAViewEqualTheLockingReads(t *testing.T) {
	t.Parallel()
	type document struct {
		name string
		doc  *crdt.Doc
		frag *crdt.YXmlFragment
		// refused is what Read must refuse the document with: "" for nothing, "schema" for
		// ErrSchema alone, "unknown" for ErrUnknownElement.
		refused string
	}
	var documents []document
	for _, corpus := range corpusMarkdown(t) {
		tree, err := Parse(corpus.markdown)
		if err != nil {
			t.Fatalf("%s: %v", corpus.name, err)
		}
		doc, frag := writeTree(t, tree, crdt.WithClientID(1))
		documents = append(documents, document{name: corpus.name, doc: doc, frag: frag})
	}
	for _, refused := range []struct{ name, element, refused string }{
		{"a document outside the schema", "callout", "schema"},
		{"a document holding an element this build cannot read", "future_block", "unknown"},
	} {
		doc := crdt.New(crdt.WithClientID(1))
		frag := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) {
			frag.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
			frag.InsertElement(txn, 1, crdt.NewYXmlElement(refused.element))
		})
		documents = append(documents, document{name: refused.name, doc: doc, frag: frag, refused: refused.refused})
	}
	sharedWrites := 0
	for _, document := range documents {
		probe := document.doc.GetMap("probe")
		inView := readInACommitNote(t, document.doc, document.frag, probe, 1)

		children := document.frag.Children()
		if len(inView.blocks) != len(children) {
			t.Fatalf("%s: the view read %d top-level blocks, the fragment holds %d", document.name, len(inView.blocks), len(children))
		}
		for index, child := range children {
			element, ok := child.(*crdt.YXmlElement)
			if !ok {
				t.Fatalf("%s: top-level child %d is %T", document.name, index, child)
			}
			want, wantErr := ReadBlockForRendering(element)
			if diff := refusalsDiffer(inView.blockErrs[index], wantErr); diff != "" {
				t.Errorf("%s block %d: %s", document.name, index, diff)
				continue
			}
			if wantErr == nil && readerDump(inView.blocks[index]) != readerDump(want) {
				t.Errorf("%s block %d: ReadBlockForRenderingInView read\n%s\nReadBlockForRendering read\n%s",
					document.name, index, readerDump(inView.blocks[index]), readerDump(want))
			}
		}

		owned, ownedErr := inView.owned, inView.ownedErr
		if ownedErr == nil {
			valid, err := ValidateReadDocument(owned)
			owned, ownedErr = valid.Node(), err
		}
		want, wantErr := Read(document.frag)
		switch document.refused {
		case "schema":
			if !errors.Is(wantErr, ErrSchema) || errors.Is(wantErr, ErrUnknownElement) {
				t.Fatalf("%s: Read = %v, want ErrSchema alone", document.name, wantErr)
			}
		case "unknown":
			if !errors.Is(wantErr, ErrUnknownElement) {
				t.Fatalf("%s: Read = %v, want ErrUnknownElement", document.name, wantErr)
			}
		default:
			if wantErr != nil {
				t.Fatalf("%s: Read = %v", document.name, wantErr)
			}
		}
		if diff := refusalsDiffer(ownedErr, wantErr); diff != "" {
			t.Errorf("%s: ReadOwnedInView then ValidateReadDocument against Read: %s", document.name, diff)
			continue
		}
		if wantErr != nil {
			continue
		}
		first := readerDump(owned)
		if first != readerDump(want) {
			t.Errorf("%s: ReadOwnedInView then ValidateReadDocument read\n%s\nRead read\n%s", document.name, first, readerDump(want))
			continue
		}

		sharedWrites += scribble(owned)
		second := readInACommitNote(t, document.doc, document.frag, probe, 2)
		if second.ownedErr != nil {
			t.Errorf("%s: the second ReadOwnedInView, after a write into the first's tree: %v", document.name, second.ownedErr)
			continue
		}
		if got := readerDump(second.owned); got != first {
			t.Errorf("%s: a write into the owned tree changed the second read inside a view:\n%s\nwant\n%s", document.name, got, first)
		}
		if again, err := Read(document.frag); err != nil || readerDump(again) != first {
			t.Errorf("%s: a write into the owned tree changed Read: %v", document.name, err)
		}
	}
	if sharedWrites == 0 {
		t.Fatal("no owned tree held a map or a slice a read without a copy shares with its document, so no write tested the copy")
	}

	// This document has no update observer or log, so its commits need not encode its values.
	// It can retain a native []string, which ygo's update encoder does not support.
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	paragraph := crdt.NewYXmlElement("paragraph")
	paragraph.SetAttributeValue(nil, "futureList", []any{"original"})
	nativeList := []string{"native before"}
	paragraph.SetAttributeValue(nil, "futureStrings", nativeList)
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, "link", crdt.Attributes{
		"link": map[string]any{"href": "https://a.example/", "futureMap": map[string]any{"label": "original"}},
	})
	paragraph.InsertText(nil, 0, text)
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, paragraph) })
	element := frag.Children()[0].(*crdt.YXmlElement)
	var owned *Node
	var ownedErr error
	doc.View(func(view *crdt.ApplyView) {
		owned, ownedErr = ReadOwnedInView(view, frag)
	})
	if ownedErr != nil {
		t.Fatal(ownedErr)
	}
	snapshotList, ok := owned.Children[0].Attrs.carried["futureStrings"].([]string)
	if !ok || len(snapshotList) != 1 || snapshotList[0] != "native before" {
		t.Fatalf("the owned read holds futureStrings %v (%T), want the native []string it read", snapshotList, owned.Children[0].Attrs.carried["futureStrings"])
	}
	// Mutate the retained native list, not a value converted from []any by a read. Check that
	// the document really changed while the owned snapshot kept its earlier value.
	doc.Transact(func(*crdt.Transaction) { nativeList[0] = "native after" })
	if held, ok := element.GetAttributeValues()["futureStrings"].([]string); !ok || len(held) != 1 || held[0] != "native after" {
		t.Fatalf("the document holds futureStrings %v, want the native list changed in place", held)
	}
	if snapshotList[0] != "native before" {
		t.Errorf("the earlier owned read holds futureStrings %v after the document's native list changed, want [native before]", snapshotList)
	}

	// Control: the same writes into a block read without ownedValue's copy reach the document,
	// so a read inside a view that shared the document's values fails the rows above. The block
	// holds lists under attributes pmdoc does not declare, and a link whose mark carries a map,
	// the values a read carries as the document holds them.
	unowned, err := ReadBlockForRendering(element)
	if err != nil {
		t.Fatal(err)
	}
	before := readerDump(unowned)
	if scribble(unowned) == 0 {
		t.Fatal("control: the block holds no map or slice a read without a copy shares")
	}
	if after, err := ReadBlockForRendering(element); err != nil || readerDump(after) == before || !strings.Contains(readerDump(after), "scribbled") {
		t.Fatalf("control: a write into a block read without a copy left the document as it was (%v):\n%s", err, before)
	}
}
