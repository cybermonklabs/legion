package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func TestIssueTreeReadsEachSourcesDisplayModeOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRTX")
	issue := createAtCutIssue(t, handler, "TRTX", "The **tree**", map[string]any{
		"spec": ":::requirement{#noted}\nRead the note[^tree].\n:::\n\n[^tree]: The shared definition.\n",
	})
	base := "/api/v1/issues/" + issue
	comment := createThreadComment(t, handler, issue, map[string]any{
		"body": footedBody("The comment's **words**."),
	}, "alice")
	message := decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, base+"/messages",
		map[string]any{"body": footedBody("The message's **words**.")}, "alice"))
	ask := decodeBody[model.Ask](t, asOfWrite(t, handler, http.MethodPost, base+"/asks",
		map[string]any{"question": "Which **tree**?\n\n" + bodyTreeFooter}, "alice"))
	notes := createIssueDocument(t, handler, issue, "tree-notes.md", ":::decision{#marked}\n\ufeffKeep the mark.\n:::\n")
	notesRef := qmArtifactRefKey(t, database, notes.ID)
	const lens = "cd48a101-2899-4871-9d60-895eb8e5c52f"
	seedExec(t, database, "store the tree's lens", `
		insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		values ('lens',$1,'lens','project','live','{"text":"Inspect the **tree**"}',now(),'{"kind":"user","id":"alice"}',0,'TRTX')`, lens)
	seedExec(t, database, "place the lens under the issue", `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('lens',$1,'part_of','issue',$2,now(),'{"kind":"user","id":"alice"}',0,true)`, lens, issue)
	child := createAtCutIssue(t, handler, "TRTX", "The **child**", map[string]any{"parent": issue})

	path := "/api/v2/issues/" + issue + "/tree"
	for _, target := range []string{path, path + "?kind=issue"} {
		t.Run(target, func(t *testing.T) {
			for _, trees := range []bool{false, true} {
				response := treesRequest(t, handler, target, trees)
				answer := decodeBody[displaymodel.IssueTreeRead](t, response)
				var got []string
				noted := false
				for _, node := range answer.Nodes {
					got = append(got, node.ID)
					noted = noted || node.BlockID == "noted"
					if !trees {
						if len(node.TextTree) != 0 || bytes.Contains(response.Body.Bytes(), []byte(`"text_tree"`)) {
							t.Errorf("%s carries a tree without the header", node.ID)
						}
						continue
					}
					if node.Text == "" {
						continue
					}
					if len(node.TextTree) == 0 {
						t.Errorf("%s %s answers %q with no tree", node.Kind, node.ID, node.Text)
						continue
					}
					if node.BlockID == "noted" {
						requireFootnotedTree(t, "the tree's requirement", json.RawMessage(node.TextTree),
							&footnotedReference{label: "tree", follows: "Read the note"}, "Read the note", ".")
						continue
					}
					markdown := node.Text
					if node.Kind == "block" {
						markdown = pmdoc.PieceMarkdown(markdown)
					}
					want := pmdoc.DisplayJSON(markdown, texttrees.ModeOfKind(node.Kind))
					if !bytes.Equal(sameShape(t, json.RawMessage(node.TextTree)), sameShape(t, want)) {
						t.Errorf("%s %s tree = %s, want %s", node.Kind, node.ID, node.TextTree, want)
					}
					if node.ID == comment.ID || node.ID == message.ID {
						requireTreeWithoutTheFooter(t, node.ID, json.RawMessage(node.TextTree), "The comment's ", "The message's ")
					}
					if node.ID == ask.ID {
						requireTreeKeepsTheFooter(t, node.ID, "the ask's source mode", json.RawMessage(node.TextTree))
					}
				}
				want := []string{issue, comment.ID, message.ID, ask.ID, notesRef, notesRef + "#marked", lens}
				if strings.Contains(target, "kind=issue") {
					want = []string{child}
				}
				for _, id := range want {
					if !slices.Contains(got, id) {
						t.Errorf("the tree omits seeded node %s; got %v", id, got)
					}
				}
				if target == path && !noted {
					t.Error("the tree omits the requirement with a document-level footnote")
				}
			}
		})
	}
}

func TestIssueTreeByteBoundIncludesDisplayTreesAndKeepsTheContinuation(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRBT")
	issue := createAtCutIssue(t, handler, "TRBT", "A byte-bounded tree", nil)
	var want []string
	for n := range 16 {
		comment := createThreadComment(t, handler, issue, map[string]any{
			"body": fmt.Sprintf("Comment %d\n\n", n) + strings.Repeat("A paragraph.\n\n", 900),
		}, "alice")
		want = append(want, comment.ID)
	}
	path := "/api/v2/issues/" + issue + "/tree"
	var got []string
	pages := 0
	for target := path; target != ""; pages++ {
		if pages >= len(want) {
			t.Fatal("the byte-bounded continuation did not finish")
		}
		response := treesRequest(t, handler, target, true)
		if response.Body.Len() > issuetree.MaxBytes {
			t.Fatalf("tree page has %d bytes, above %d", response.Body.Len(), issuetree.MaxBytes)
		}
		answer := decodeBody[displaymodel.IssueTreeRead](t, response)
		for _, node := range answer.Nodes {
			if node.Kind != "comment" {
				continue
			}
			if len(node.TextTree) == 0 {
				t.Errorf("comment %s has no tree", node.ID)
			}
			got = append(got, node.ID)
		}
		target = ""
		if answer.Cursor != nil {
			target = path + "?" + url.Values{"branch": {issue}, "cursor": {*answer.Cursor}}.Encode()
		}
	}
	if pages < 2 || !slices.Equal(got, want) {
		t.Fatalf("%d pages answered comment IDs %v, want each once in order: %v", pages, got, want)
	}
}
