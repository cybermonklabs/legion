package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

var fieldWriteTools = []string{
	"dispatch_issue",
	"dispatch_issue_update",
	"dispatch_issue_blocker_add",
	"dispatch_issue_blocker_remove",
	"dispatch_claim",
	"dispatch_follow",
	"dispatch_unfollow",
	"dispatch_suggest",
	"dispatch_doc_edit",
}

func TestTheAgentsCatalogueHoldsNoWriteTool(t *testing.T) {
	t.Parallel()
	reads := goingtools.Reads()
	if len(reads) == 0 {
		t.Fatal("read discovery enumerated nothing")
	}
	for _, tool := range reads {
		if slices.Contains(fieldWriteTools, tool.Spec.Name) {
			t.Errorf("agent read discovery exposes field write %s", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			if route.Method != http.MethodGet {
				t.Errorf("agent read discovery exposes %s %s", route.Method, route.Pattern)
			}
		}
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unapproved field write reached a person route: %s %s", r.Method, r.URL)
		return nil, nil
	})
	for _, name := range fieldWriteTools {
		tool, found := goingtools.Lookup(name)
		if !found {
			continue
		}
		if _, err := candidateReadForTest(t.Context(), doer, name, tool.Spec.Example); err == nil {
			t.Errorf("candidate reads accepted %s with its declared example", name)
		}
	}
}
