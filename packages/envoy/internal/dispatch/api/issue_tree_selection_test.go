package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueTreePlacesAnOrdinaryDocumentsCheckUnderOneRequirement(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRCK")
	issue := createAtCutIssue(t, handler, "TRCK", "One check parent", map[string]any{
		"spec": ":::requirement{#need}\nKeep the check once.\n:::\n",
	})
	document := createIssueDocument(t, handler, issue, "notes.md", checkServing("proof", "dispatch://"+issue+"/spec#b-need"))
	check := qmArtifactRefKey(t, database, document.ID) + "#proof"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			response := treesRequest(t, handler, "/api/v2/issues/"+issue+"/tree", trees)
			answer := decodeBody[displaymodel.IssueTreeRead](t, response)
			count := 0
			for _, node := range answer.Nodes {
				if node.ID != check {
					continue
				}
				count++
				if node.Parent == nil || node.Parent.Kind != "block" || node.Parent.ID != issue+"/spec#need" {
					t.Errorf("check parent = %+v, want the served requirement", node.Parent)
				}
				if trees != (len(node.TextTree) > 0) {
					t.Errorf("trees=%t: check tree = %s", trees, node.TextTree)
				}
			}
			if count != 1 {
				t.Errorf("tree places the check %d times, want once", count)
			}
		})
	}
}

func TestIssueTreeKeepsChecksWhoseRequirementIsUnreachable(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, spec string
		reachable  bool
	}{
		{name: "quote", spec: "> :::requirement{#need}\n> Keep the check.\n> :::\n"},
		{name: "list", spec: "- An item.\n\n  :::requirement{#need}\n  Keep the check.\n  :::\n"},
		{name: "typed-under-quote", spec: "> ::::callout{#outer kind=\"note\" title=\"\"}\n> :::requirement{#need}\n> Keep the check.\n> :::\n> ::::\n"},
		{name: "typed", spec: "::::callout{#outer kind=\"note\" title=\"\"}\n:::requirement{#need}\nKeep the check.\n:::\n::::\n", reachable: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			createTestProject(t, handler, "TRUR")
			issue := createAtCutIssue(t, handler, "TRUR", "Reachable check parent", map[string]any{"spec": fixture.spec})
			document := createIssueDocument(t, handler, issue, "notes.md", checkServing("proof", "dispatch://"+issue+"/spec#b-need"))
			documentRef := qmArtifactRefKey(t, database, document.ID)
			check := documentRef + "#proof"
			for _, trees := range []bool{false, true} {
				t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
					root := "/api/v2/issues/" + issue + "/tree"
					answer := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, root, trees))
					parentKind, parentID, documentChildren := "artifact", documentRef, 1
					if fixture.reachable {
						parentKind, parentID, documentChildren = "block", issue+"/spec#need", 0
					}
					checks, documents := 0, 0
					for _, node := range answer.Nodes {
						switch node.ID {
						case check:
							checks++
							if node.Parent == nil || node.Parent.Kind != parentKind || node.Parent.ID != parentID {
								t.Errorf("check parent = %+v, want %s %s", node.Parent, parentKind, parentID)
							}
							if trees != (len(node.TextTree) > 0) {
								t.Errorf("trees=%t: check tree = %s", trees, node.TextTree)
							}
						case documentRef:
							documents++
							if node.ChildCount != documentChildren || node.ChildrenCursor != nil {
								t.Errorf("document children = %d cursor=%v, want %d without continuation", node.ChildCount, node.ChildrenCursor, documentChildren)
							}
						}
					}
					if checks != 1 || documents != 1 || answer.Cursor != nil || answer.Remaining != nil {
						t.Fatalf("tree places check %d times and document %d times with cursor=%v remaining=%v",
							checks, documents, answer.Cursor, answer.Remaining)
					}
					branch := root + "?" + url.Values{"branch": {parentID}}.Encode()
					page := decodeBody[displaymodel.IssueTreeRead](t, treesRequest(t, handler, branch, trees))
					if len(page.Nodes) != 1 || page.Nodes[0].ID != check || page.Cursor != nil || page.Remaining != nil {
						t.Fatalf("selected parent branch = %+v, want the check once without continuation", page)
					}
				})
			}
		})
	}
}

func TestIssueTreeKeepsLongDocumentsWithoutRetryingUnprojectableBlocks(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "TRLG")
	issue := createAtCutIssue(t, handler, "TRLG", "Long document source", nil)
	name := strings.Repeat("d", 2600-len(issue+"/-md")) + ".md"
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]any{"name": name, "content": boundCallout("x")}, "alice")
	requireTaken(t, "create the supported long document", created, http.StatusCreated)
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	if len(document.RefKey) != 2600 {
		t.Fatalf("document reference has %d bytes, want 2600", len(document.RefKey))
	}
	root := "/api/v2/issues/" + issue + "/tree"
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			response := treesRequest(t, handler, root, trees)
			answer := decodeBody[displaymodel.IssueTreeRead](t, response)
			found := false
			for _, node := range answer.Nodes {
				if node.Kind == "block" && strings.HasPrefix(node.ID, document.RefKey+"#") {
					t.Errorf("tree places an unprojectable block %q", node.ID)
				}
				if node.Kind == "artifact" && node.ID == document.RefKey {
					found = true
					if node.ChildCount != 0 || node.ChildrenCursor != nil {
						t.Errorf("long document counts unprojectable children: %+v", node)
					}
				}
			}
			if !found {
				t.Error("tree omits the supported long document")
			}
			for _, branch := range []string{document.RefKey, document.RefKey + "#x"} {
				response := treesRequest(t, handler, root+"?"+url.Values{"branch": {branch}}.Encode(), trees)
				page := decodeBody[displaymodel.IssueTreeRead](t, response)
				if len(page.Nodes) != 0 || page.Cursor != nil || page.Remaining != nil {
					t.Errorf("unprojectable branch returns nodes or continuation: %+v", page)
				}
			}
		})
	}
}
