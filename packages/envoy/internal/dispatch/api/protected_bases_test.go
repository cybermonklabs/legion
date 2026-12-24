package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	if _, err := database.Pool.Exec(ctx, `
		with created as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1,'PBAS',1,'Finalize without a GitHub App','{"kind":"user","id":"alice"}','U')
			returning key
		)
		insert into issue_engine_state (issue_key, mode) select key, 'a2' from created`, issue); err != nil {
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

func TestProtectedBasesNeedsAVisibleRepositoryAndAFullMember(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	f.project(t, "HIDDEN")
	f.project(t, "SEEN")
	f.makePrivate(t, "HIDDEN")
	wantAccess(t, "list the limited member on SEEN", f.send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK, apicode.Code{})
	seedExec(t, f.database, "configure separate repositories", `update projects set default_repo=case key
		when 'SEEN' then 'acme/seen' else 'acme/hidden' end where key in ('SEEN','HIDDEN')`)

	for _, row := range []struct {
		name, person, repo string
		status             int
	}{
		{"hidden", accessFull, "hidden", http.StatusForbidden},
		{"limited", accessRestricted, "seen", http.StatusForbidden},
		{"visible", accessFull, "seen", http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := f.send(t, http.MethodPut, "/api/v2/repositories/acme/"+row.repo+"/protected-bases",
				engineevent.EngineProtectedBasesRequest{RequestID: uuid.NewString(), AuthorityEpoch: []byte("null"), BaseRefs: []string{"release"}}, row.person)
			if response.Code != row.status {
				t.Errorf("PUT: %d %s; want %d", response.Code, response.Body, row.status)
			}
			var stored bool
			if err := f.database.Pool.QueryRow(t.Context(), `select exists (select from repository_protected_bases
				where repo = $1 and base_ref = 'release')`, "acme/"+row.repo).Scan(&stored); err != nil || stored != (row.status == http.StatusOK) {
				t.Errorf("stored = %t, error = %v; want stored only for an authorized write", stored, err)
			}
		})
	}
}

func TestProtectedBasesRequiresEveryConfiguringProject(t *testing.T) {
	t.Parallel()
	for _, private := range []string{"DEFAULTS", "OVERRIDE"} {
		t.Run(private, func(t *testing.T) {
			f := newAccessFixture(t, testServerOptions{})
			f.project(t, "DEFAULTS")
			issue := f.project(t, "OVERRIDE")
			seedExec(t, f.database, "project repository", `update projects set default_repo='acme/shared' where key='DEFAULTS'`)
			seedExec(t, f.database, "issue repository", `update issues set repo='acme/shared' where key=$1`, issue)
			person := personalTokenOwnedBy(t, f.database, accessFull, model.ScopePerson)
			put := func(branch string) *httptest.ResponseRecorder {
				return agentRequest(t, f.handler, http.MethodPut, "/api/v2/repositories/acme/shared/protected-bases",
					engineevent.EngineProtectedBasesRequest{RequestID: uuid.NewString(), AuthorityEpoch: []byte("null"), BaseRefs: []string{branch}}, person)
			}
			requireTaken(t, "both projects visible", put("release"), http.StatusOK)
			f.makePrivate(t, private)
			wantAccess(t, "only one project visible", put("staging"), http.StatusForbidden, apicode.ProjectScope)
			var kept []string
			if err := f.database.Pool.QueryRow(t.Context(), `select array_agg(base_ref) from repository_protected_bases
				where repo='acme/shared' and source='explicit'`).Scan(&kept); err != nil || len(kept) != 1 || kept[0] != "release" {
				t.Fatalf("protected bases after refusal = %v (%v); want only release", kept, err)
			}
		})
	}
}

func TestProtectedBasesReplaysItsFirstAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key,name,default_assignee,default_repo)
		values ('PBAS','protected','alice','acme/widgets')`); err != nil {
		t.Fatal(err)
	}
	person := personalTokenHolding(t, database, model.ScopePerson)
	other := personalTokenOwnedBy(t, database, "bob", model.ScopePerson)
	put := func(token, id, branch string, epoch int64) *httptest.ResponseRecorder {
		return agentRequest(t, handler, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases",
			engineevent.EngineProtectedBasesRequest{RequestID: id, RunEpoch: epoch, AuthorityEpoch: []byte("null"), BaseRefs: []string{branch}}, token)
	}
	if bad := put(person, uuid.NewString(), "bad", 1); bad.Code != http.StatusBadRequest {
		t.Errorf("repository protection accepted an issue epoch: %d %s", bad.Code, bad.Body)
	}
	firstID := uuid.NewString()
	first := put(person, firstID, "main", 0)
	requireTaken(t, "store the first protection", first, http.StatusOK)
	requireTaken(t, "replace protection under another ID", put(other, uuid.NewString(), "release", 0), http.StatusOK)
	refused := put(other, firstID, "main", 0)
	requireTaken(t, "another person cannot replay the first answer", refused, http.StatusForbidden)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, refused)
	if answer.RequestID != firstID || answer.RequestKind != "protected_bases" || answer.Answer != "refused" ||
		answer.Reason == nil || *answer.Reason != "writer_not_permitted" || string(answer.Result) != "null" {
		t.Errorf("another requester got %s", refused.Body)
	}
	retry := put(person, firstID, "main", 0)
	requireTaken(t, "replay the first answer", retry, http.StatusOK)
	if retry.Body.String() != first.Body.String() {
		t.Errorf("retry answered %s; want exact first answer %s", retry.Body, first.Body)
	}
	requireTaken(t, "one ID cannot change the repository twice", put(person, firstID, "changed", 0), http.StatusConflict)
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from engine_requests
		where request_id=$1 and kind='protected_bases' and repository='acme/widgets' and answer='committed'`, firstID).Scan(&count); err != nil || count != 1 {
		t.Errorf("repository ledger entries = %d (%v); want one", count, err)
	}
	var kept []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(base_ref order by base_ref)
		from repository_protected_bases where repo='acme/widgets' and source='explicit'`).Scan(&kept); err != nil || len(kept) != 1 || kept[0] != "release" {
		t.Fatalf("the replay re-applied the first write: %v (%v)", kept, err)
	}
}
