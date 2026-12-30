package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestRepositoryFactsReadsTheProjectRoute(t *testing.T) {
	const commit, before = "0d4f30180d4f30180d4f30180d4f30180d4f3018", "9c3e2f079c3e2f079c3e2f079c3e2f079c3e2f07"
	answer := map[string]any{
		"repository": "acme/widgets",
		"branch":     map[string]any{"name": "main", "commit": commit, "before": before, "delivery": "d-2", "pushed_at": 1798650000000, "received_at": 1798650000123},
		"default_branch": map[string]any{"repository": "acme/widgets", "repository_id": "541", "name": "trunk", "previous": "main",
			"delivery": "d-3", "received_at": 1798650000456},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/ACME/repository-facts" {
			t.Errorf("request = %s %s, want GET /api/v2/projects/ACME/repository-facts", r.Method, r.URL.Path)
		}
		query := r.URL.Query()
		if query.Get("repository") != "acme/widgets" || query.Get("repository_id") != "541" || query.Get("branch") != "main" {
			t.Errorf("query = %s, want repository=acme/widgets, repository_id=541 and branch=main", r.URL.RawQuery)
		}
		assertBearer(t, r)
		writeJSON(t, w, answer)
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	facts, err := client.RepositoryFacts(context.Background(), "ACME", RepositoryFactsQuery{Repository: "acme/widgets", RepositoryID: "541", Branch: "main"})
	if err != nil {
		t.Fatalf("read the facts: %v", err)
	}
	want := RepositoryBranchFact{Name: "main", Commit: commit, Before: before, Delivery: "d-2", PushedAt: 1798650000000, ReceivedAt: 1798650000123}
	if facts.Branch == nil || *facts.Branch != want {
		t.Fatalf("branch = %+v, want %+v", facts.Branch, want)
	}
	wantDefault := RepositoryDefaultBranchFact{Repository: "acme/widgets", RepositoryID: "541", Name: "trunk", Previous: "main", Delivery: "d-3", ReceivedAt: 1798650000456}
	if facts.DefaultBranch == nil || *facts.DefaultBranch != wantDefault {
		t.Fatalf("default branch = %+v, want %+v", facts.DefaultBranch, wantDefault)
	}
	issued := time.UnixMilli(1798650000200)
	if !facts.Branch.Holds("d-2", issued) || facts.Branch.Holds("d-9", issued) || !facts.DefaultBranch.Holds("d-9", issued) {
		t.Fatal("Holds must take the notice's own delivery or a later receipt, and nothing older")
	}

	answer["branch"] = map[string]any{"name": "release", "commit": commit, "delivery": "d-2", "received_at": 1798650000123}
	if _, err := client.RepositoryFacts(context.Background(), "ACME", RepositoryFactsQuery{Repository: "acme/widgets", RepositoryID: "541", Branch: "main"}); err == nil {
		t.Fatal("facts of another branch were taken")
	}
}

func TestRepositoryFactsOfAnOlderDispatchIsNoRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NO_ROUTE","error":"no route for GET ` + r.URL.Path + `","hint":"GET /api/v2 lists every route"}`))
	}))
	defer server.Close()
	_, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).
		RepositoryFacts(context.Background(), "ACME", RepositoryFactsQuery{Repository: "acme/widgets", Branch: "main"})
	if !NoRoute(err) {
		t.Fatalf("error = %v, want NoRoute", err)
	}
}
