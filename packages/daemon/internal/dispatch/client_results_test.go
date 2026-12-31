package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestIssueRowKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/ACME-1?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(t, w, map[string]any{"key": "ACME-1", "external_links": []map[string]any{{"url": "https://github.com/acme/widgets/pull/70", "kind": "github_pr"}, {"url": "https://tracker.example/ACME-1"}}})
	}))
	defer server.Close()
	issue, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	want := []IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	if !reflect.DeepEqual(issue.Links, want) {
		t.Fatalf("the links = %+v, want %+v", issue.Links, want)
	}
}
