package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-architecture holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-architecture",
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
	"GET /api/v2/projects/{key}/architecture",
	"GET /api/v2/projects/{key}/architecture-sources",
	"POST /api/v2/projects/{key}/architecture-syncs",
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
)

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/projects/{key}/architecture":         {from: "GET /api/v1/projects/{key}/architecture"},
	"GET /api/v2/projects/{key}/architecture-sources": {from: "GET /api/v1/projects/{key}/architecture-sources"},
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v2/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTreeV2"},
	{route: "GET /api/v2/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSourcesV2"},
})

var _ = AddTourSteps("projects-architecture", projectsArchitectureTourSteps)

// projectsArchitectureTourSteps are the route tour's steps of a project's architecture routes:
// each route, and the sync of one named source and of every source.
func projectsArchitectureTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onSource := func(body func(repo string) any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			project, repo := tour.architectureSource(t)
			owner, name, _ := strings.Cut(repo, "/")
			request := tourRequest{Path: map[string]string{"key": project, "owner": owner, "repo": name}, As: alice}
			if body != nil {
				request.Body = body(repo)
			}
			return request
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/architecture", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project, _ := tour.architectureSource(t)
				return tourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/architecture-sources", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project, _ := tour.architectureSource(t)
				return tourRequest{Path: map[string]string{"key": project}, Query: url.Values{"limit": {"1"}}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Status: http.StatusNoContent,
			Setup: onSource(nil),
			Missing: []tourMissing{
				projectMissing[0],
				{Param: "owner", Value: "no-such-owner", Code: apicode.SourceNotFound},
				{Param: "repo", Value: "no-such-source", Code: apicode.SourceNotFound},
			},
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				owner, name, _ := strings.Cut(tour.architectureRepo(t), "/")
				return tourRequest{
					Path: map[string]string{"key": tour.project(t), "owner": owner, "repo": name},
					Body: map[string]any{"branch": "main"}, As: alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Status: http.StatusOK,
			Setup:   onSource(func(repo string) any { return map[string]any{"repos": []string{repo}} }),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Name: "every source", Status: http.StatusOK,
			Setup:   onSource(func(string) any { return map[string]any{} }),
			Missing: projectMissing,
		},
	}
}
