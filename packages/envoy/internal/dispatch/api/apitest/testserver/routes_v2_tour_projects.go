//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (tour *RouteTour) GrantedRepo(t *testing.T) string {
	t.Helper()
	const installation = apitest.TourInstallation + 8000
	repo := "tour/granted-" + uuid.NewString()[:8]
	app := apitest.GrantedArchitecture(t, repo)
	tour.Github.AnswerRepository(repo, app)
	tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{
		"id": installation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), app.ServeHTTP)
	return repo
}

func (tour *RouteTour) ArchitectureSource(t *testing.T) (project, repo string) {
	t.Helper()
	project, repo = tour.Project(t), tour.ArchitectureRepo(t)
	PutSource(t, tour.Handler, project, repo, "main")
	return project, repo
}

func (tour *RouteTour) SpecSource(t *testing.T) (project, repo string) {
	t.Helper()
	project, repo = tour.Project(t), tour.ArchitectureRepo(t)
	saved := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/projects/"+project+"/spec-sources/"+repo,
		map[string]any{"branch": "main"}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("save the spec source %s of %s: %d %s", repo, project, saved.Code, saved.Body.String())
	}
	return project, repo
}

func (tour *RouteTour) Priority(t *testing.T) string {
	t.Helper()
	id := fmt.Sprintf("tour-priority-%d", tour.Keys.Add(1))
	if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/priorities", map[string]any{
		"id": id, "title": "A toured priority " + id,
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("write priority %s: %d %s", id, created.Code, created.Body.String())
	}
	return id
}

func (tour *RouteTour) NearCopyCheck(t *testing.T) (project, id string) {
	t.Helper()
	project = tour.ProjectOf(t, tour.Issue(t))
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1
	`, project).Scan(&id); err != nil {
		t.Fatalf("read the near-copy check of %s's create: %v", project, err)
	}
	return project, id
}

func (tour *RouteTour) Repository(t *testing.T) (project, repo string) {
	t.Helper()
	project, repo = tour.Project(t), "tour/mapped-"+uuid.NewString()[:8]
	if _, err := tour.Database.Pool.Exec(t.Context(), `
		insert into repo_projects (repo, project, is_default, created_by) values ($1, $2, false, '{"kind":"user","id":"alice"}')
	`, repo, project); err != nil {
		t.Fatalf("store the mapping of %s to %s: %v", repo, project, err)
	}
	return project, repo
}
