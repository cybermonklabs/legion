package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProtectedBasesRequiresPersonAndConfiguredRepository(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	for _, p := range []struct{ key, repo string }{{"PBAS", "acme/widgets"}, {"PFRN", "acme/foreign"}} {
		if _, err := database.Pool.Exec(ctx, `insert into projects (key,name,default_assignee,default_repo) values ($1,$1,'alice',$2)`, p.key, p.repo); err != nil {
			t.Fatal(err)
		}
	}
	const prefix = "/api/v2/repositories/acme/"
	body := map[string]any{"base_refs": []string{"main", "release"}}
	person := personalTokenHolding(t, database, model.ScopePerson)
	invalid := newDispatchRequest(t, http.MethodPut, prefix+"widgets/protected-bases", body, "")
	invalid.Header.Set("Authorization", "Bearer "+person)
	rejected := httptest.NewRecorder()
	handler.ServeHTTP(rejected, invalid)
	requireTaken(t, "reject a body missing the shared request fields", rejected, http.StatusBadRequest)
	for _, row := range []struct {
		path, token   string
		status, count int
	}{
		{prefix + "widgets/protected-bases", "", http.StatusUnauthorized, 0},
		{prefix + "widgets/protected-bases", "agent-token", http.StatusForbidden, 0},
		{prefix + "unconfigured/protected-bases", person, http.StatusForbidden, 0},
		{prefix + "widgets/protected-bases", person, http.StatusOK, 2},
	} {
		request := newDispatchRequest(t, http.MethodPut, row.path, engineevent.EngineProtectedBasesRequest{
			RequestID: uuid.NewString(), AuthorityEpoch: []byte("null"), BaseRefs: []string{"main", "release"},
		}, "")
		if row.token != "" {
			request.Header.Set("Authorization", "Bearer "+row.token)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, request)
		if res.Code != row.status {
			t.Fatalf("PUT %s: %d %s; want %d", row.path, res.Code, res.Body, row.status)
		}
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from repository_protected_bases where repo in ('acme/widgets','acme/foreign')`).Scan(&count); err != nil || count != row.count {
			t.Fatalf("protected bases count = %d, %v; want %d", count, err, row.count)
		}
	}
	const issue = "PBAS-1"
	if _, err := database.Pool.Exec(ctx, `insert into issues(key,project_key,number,title,created_by,rank,mode)
		values ($1,'PBAS',1,'Finalize without a GitHub App','{"kind":"user","id":"alice"}','U','a2')`, issue); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, deps.Events, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 20, HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "merged",
		IssueKey: new(issue), AttributionSource: "branch", AttributionComplete: true, MergeCommitSHA: strings.Repeat("b", 40),
	}); err != nil {
		t.Fatal(err)
	}
	var protected bool
	if err := database.Pool.QueryRow(ctx, `select protected_base from work_pr_finalized where issue_key=$1 and number=20`, issue).
		Scan(&protected); err != nil || !protected {
		t.Fatalf("merge after explicit protection: protected_base=%t (%v); want true", protected, err)
	}
}
