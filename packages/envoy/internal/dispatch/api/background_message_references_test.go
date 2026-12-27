package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (f backgroundMessageFixture) seedReferenceReaders(t *testing.T) {
	t.Helper()
	for _, login := range []string{"summary-alpha-only@example.com", "summary-both-projects@example.com"} {
		seedMember(t, f.database, f.deps, login, "restricted", "LOCK")
	}
	seedMember(t, f.database, f.deps, "summary-both-projects@example.com", "restricted", "LATE")
}

func (f backgroundMessageFixture) requireReferenceVisibility(t *testing.T, before bool) {
	t.Helper()
	for _, login := range []string{"summary-alpha-only@example.com", "summary-both-projects@example.com"} {
		want := 0
		if before || login == "summary-both-projects@example.com" {
			want = 1
		}
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			answer := dispatchRequest(t, f.handler, http.MethodGet, path, nil, login)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s reads %s: status=%d body=%s", login, path, answer.Code, answer.Body.String())
			}
			if want == 0 && (strings.Contains(answer.Body.String(), f.message.ID) || strings.Contains(answer.Body.String(), f.message.Body)) {
				t.Errorf("%s's %s exposes the repaired summary: %s", login, path, answer.Body.String())
			}
			return answer
		}
		path := "/api/v1/issues/" + f.referenced + "/references"
		listed := decodeBody[model.IssueReferences](t, read(path))
		if listed.Truncated || len(listed.Links) != 0 || len(listed.LinkedFrom) != want {
			t.Errorf("%s's references list has outgoing=%d incoming=%d truncated=%t, want 0/%d/false", login, len(listed.Links), len(listed.LinkedFrom), listed.Truncated, want)
		}
		for _, link := range listed.LinkedFrom {
			if !f.isSummaryNode(link.Node) {
				t.Errorf("%s's references list returns %+v, want the repaired summary", login, link.Node)
			}
		}
		counts := decodeBody[issueReferenceCounts](t, read(path+"?counts=only"))
		if counts.ReferencesCount != 0 || counts.ReferencedByCount != want || counts.Truncated {
			t.Errorf("%s's reference counts = %+v, want outgoing=0 incoming=%d truncated=false", login, counts, want)
		}
		graph := decodeBody[model.GraphReferences](t, read("/api/v1/references?"+url.Values{
			"to": {"dispatch://" + f.referenced}, "kind": {"mentions"},
		}.Encode()))
		if graph.Node.Kind != "issue" || graph.Node.ID != f.referenced || len(graph.Edges) != want {
			t.Errorf("%s's graph neighbours = node %s/%s with %d edges, want issue/%s with %d", login, graph.Node.Kind, graph.Node.ID, len(graph.Edges), f.referenced, want)
		}
		for _, edge := range graph.Edges {
			if edge.Kind != "mentions" || !f.isSummaryNode(edge.Node) {
				t.Errorf("%s's graph neighbours return %+v, want the repaired summary's mention", login, edge)
			}
		}
	}
}

func (f backgroundMessageFixture) isSummaryNode(node model.GraphNode) bool {
	return node.Kind == "message" && node.ID == f.message.ID || node.Parent != nil && node.Parent.Kind == "message" && node.Parent.ID == f.message.ID
}
