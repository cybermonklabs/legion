package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestAnAdministratorSetsARepositorysOwner(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{admins: []string{"alice"}})
	createTestProject(t, handler, "OWN", "OTHER")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('limited', 'restricted');
		insert into project_access (project_key, principal_kind, principal, added_by)
			values ('OWN', 'person', 'limited', '{"kind":"user","id":"alice"}');
		insert into branch_commits (repo, branch, sha, on_branch)
			values ('acme/widgets', 'main', repeat('a', 40), true);
	`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/repositories/Acme/Widgets/project"
	write := func(person string, project any) int {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodPut, path, map[string]any{"project": project}, person).Code
	}
	if got := write("alice", "OWN"); got != http.StatusOK {
		t.Fatalf("administrator set: status %d, want 200", got)
	}
	assertOwner := func(want string) {
		t.Helper()
		var project, branchProject *string
		if err := database.Pool.QueryRow(t.Context(), `select project from repo_projects where repo = 'acme/widgets'`).Scan(&project); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select project_key from branch_commits where repo = 'acme/widgets'`).Scan(&branchProject); err != nil {
			t.Fatal(err)
		}
		if project == nil || *project != want || branchProject == nil || *branchProject != want {
			t.Fatalf("owner mapping %v, dependent branch key %v; want %s for both", project, branchProject, want)
		}
	}
	assertOwner("OWN")
	for _, person := range []string{"bob", "limited"} {
		for _, project := range []any{"OTHER", nil} {
			response := dispatchRequest(t, handler, http.MethodPut, path, map[string]any{"project": project}, person)
			if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"ADMIN_REQUIRED"`) {
				t.Fatalf("non-administrator %s changes owner: %d %s", person, response.Code, response.Body.String())
			}
			assertOwner("OWN")
		}
	}
	if got := write("alice", nil); got != http.StatusOK {
		t.Fatalf("clear public owner: status %d", got)
	}
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from repo_projects where repo = 'acme/widgets'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("clear left %d owner rows: %v", count, err)
	}
	var deployment bool
	if err := database.Pool.QueryRow(t.Context(), `select project_key is null and owner = 'deployment' from branch_commits where repo = 'acme/widgets'`).Scan(&deployment); err != nil || !deployment {
		t.Fatalf("cleared owner's dependent key is not deployment: %v", err)
	}
	if got := write("alice", "MISSING"); got != http.StatusNotFound {
		t.Fatalf("unknown project: status %d, want 404", got)
	}
	if got := write("alice", "OWN"); got != http.StatusOK {
		t.Fatalf("set again: status %d", got)
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "OWN"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'OWN'`); err != nil {
		t.Fatal(err)
	}
	for _, project := range []any{nil, "OTHER"} {
		response := dispatchRequest(t, handler, http.MethodPut, path, map[string]any{"project": project}, "alice")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"REPOSITORY_OWNER_PRIVATE"`) {
			t.Errorf("change private owner: status %d body %s", response.Code, response.Body.String())
		}
		assertOwner("OWN")
	}
	if got := write("alice", "OWN"); got != http.StatusOK {
		t.Fatalf("keep private owner: status %d", got)
	}
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/repositories/acme/widgets/project", map[string]any{}, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("missing project: status %d body %s", response.Code, response.Body.String())
	}
}
