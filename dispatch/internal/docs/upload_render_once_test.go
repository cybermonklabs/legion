//go:build testhooks

package docs

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

func countRenders(t *testing.T) func() []string {
	t.Helper()
	return recordRenders(t).rendered
}

func recordRenders(t *testing.T) *renderRecord {
	t.Helper()
	record := &renderRecord{}
	if !documentRenders.CompareAndSwap(nil, record) {
		t.Fatal("another test is recording the document's renders already")
	}
	testcleanup.Add(t, func() { documentRenders.Store(nil) })
	return record
}

func rendersOf(rendered []string, markdown string) int {
	count := 0
	for _, one := range rendered {
		if one == markdown {
			count++
		}
	}
	return count
}

func renderedList(rendered []string) string {
	quoted := make([]string, len(rendered))
	for index, one := range rendered {
		quoted[index] = "\t" + strconv.Quote(one)
	}
	return strings.Join(quoted, "\n")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestUploadRenderOnceCountsTheRendersOfAnUpload(t *testing.T) {
	const before = "The quick brown fox jumps.\n"
	withoutState := strings.NewReplacer(` state="open"`, "")
	for _, test := range []struct {
		name    string
		closed  bool
		anchors []uploadAnchor
		upload  string
		want    []string
	}{
		{name: "an open document"},
		{name: "a closed document", closed: true, want: []string{before}},
		{name: "a document with an open comment", anchors: []uploadAnchor{{MarkComment, "quick"}}},
		{name: "a document with an open question", anchors: []uploadAnchor{{MarkAsk, "quick"}}},
		{name: "a document with an open suggestion", anchors: []uploadAnchor{{MarkSuggestion, "quick"}}},
		{name: "an upload that writes a question's state", upload: checkedAsk, want: []string{withoutState.Replace(checkedAsk)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox.\n")
			settleCurrentGeneration(t, service, artifactID)
			if _, err := joinedReplaceText(service, artifactID, before, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("warm the room with a first upload: %v", err)
			}
			placed := placeUploadAnchors(t, service, artifactID, test.anchors)
			if test.closed {
				closeDocumentRoom(t, service, artifactID)
			}

			upload := cmp.Or(test.upload, "The quick brown dog.\n")
			renders := countRenders(t)
			uploaded, err := joinedReplaceText(service, artifactID, upload, model.Actor{Kind: "user", ID: "alice"})
			rendered := renders()

			if want := withoutState.Replace(upload); err != nil || uploaded != want {
				t.Fatalf("the upload wrote %q, %v, want %q", uploaded, err, want)
			}
			if !slices.Equal(rendered, test.want) {
				t.Fatalf("the upload rendered\n%s\nwant\n%s", renderedList(rendered), renderedList(test.want))
			}
			for _, anchor := range placed {
				if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(anchor.kind), anchor.id); !found {
					t.Errorf("the upload took the %s mark off the document", anchor.kind)
				}
			}
		})
	}
}

//nolint:paralleltest // it records every document render the process makes in the package variable documentRenders (countRenders), which refuses a second recorder and would count the renders of the tests beside it.
func TestTheProofOfAFirstTextAndOfARebuildIsTheirOnlyRendering(t *testing.T) {
	const markdown = "The quick brown dog.\n"
	for name, write := range map[string]func(t *testing.T, service *Service, artifactID, markdown string){
		"the first text of a document": seedServiceText,
		"a rebuild from Markdown": func(t *testing.T, service *Service, artifactID, markdown string) {
			seedServiceText(t, service, artifactID, "The first text.\n")
			rebuildFrom(t, service, artifactID, markdown)
		},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			renders := countRenders(t)
			write(t, service, artifactID, markdown)
			rendered := renders()

			if count := rendersOf(rendered, markdown); count != 0 {
				t.Errorf("the write rendered its text %d more times, want none:\n%s", count, renderedList(rendered))
			}
			if got, err := service.Text(t.Context(), artifactID); err != nil || got != markdown {
				t.Errorf("the document reads %q (%v), want %q", got, err, markdown)
			}
		})
	}
}

func TestARenderingServesATreeThatMarkdownShowsTheSame(t *testing.T) {
	t.Parallel()
	tree, err := parseInput("The quick brown fox.\n\nThe lazy dog.\n")
	if err != nil {
		t.Fatal(err)
	}
	written := renderedTree{tree: tree, token: "the token of this tree", runs: []pmdoc.BlockRun{{Edit: pmdoc.BlockKept, Blocks: 2}}}
	if written.markdown, written.offsets, written.layout, err = renderTreeWithLayout(tree); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		change       func(tree *pmdoc.Node)
		serves, same bool
	}{
		{name: "the same tree", change: func(*pmdoc.Node) {}, serves: true, same: true},
		{name: "one with a comment", change: func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c1")}}}}
		}, serves: true},
		{name: "one with another block id", change: func(tree *pmdoc.Node) { tree.Children[0].SetID("another") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stored := tree.Clone()
			test.change(stored)
			valid, err := pmdoc.ValidateDocument(stored, "Render")
			if err != nil {
				t.Fatal(err)
			}

			got, err := writtenRendering(&written, valid)

			if err != nil || got.tree != stored || got.markdown != written.markdown {
				t.Fatalf("writtenRendering answered %q (%v), want %q of the stored tree", got.markdown, err, written.markdown)
			}
			if serves := got.layout == written.layout; serves != test.serves {
				t.Errorf("the rendering of the written tree serves the stored one: %t, want %t", serves, test.serves)
			}
			if same := got.token == written.token && got.runs != nil; same != test.same {
				t.Errorf("the stored tree takes the token %q and the runs %v of the written one, want them taken: %t", got.token, got.runs, test.same)
			}
		})
	}
}
