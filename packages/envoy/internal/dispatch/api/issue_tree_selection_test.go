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
