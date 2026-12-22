package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-projects holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-projects",
	"GET /api/v1/projects/{key}/controller",
	"GET /api/v2/access/projects/{key}/repositories",
	"GET /api/v2/projects",
	"GET /api/v2/projects/{key}/controller",
	"GET /api/v2/projects/{key}/exclusion-roster",
	"PATCH /api/v2/projects/{key}",
	"POST /api/v2/projects",
	"PUT /api/v1/projects/{key}/controller",
	"PUT /api/v2/projects/{key}/controller",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/projects/{key}/controller": {
		target:    "/api/v1/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/controller": {
		target:    "/api/v2/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects": {target: "/api/v2/projects?include=default_assignee", statement: statementOf(`\bfrom\s+projects\b`)},
	// The project's repositories, served at /api/v2 alone, answer a verified service-account token
	// whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names alone, and every
	// credential of both pairs acts for P, so each is refused before the handler reads anything.
	"GET /api/v2/access/projects/{key}/repositories": {
		target:     "/api/v2/access/projects/$project/repositories",
		fromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/exclusion-roster": {
		target:     "/api/v2/projects/$project/exclusion-roster",
		fromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		status:     http.StatusForbidden,
	},
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	// Publishing requires the project's proven daemon. The bar must not propose a clear either.
	"PUT /api/v1/projects/{key}/controller",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	// Served at /api/v2 alone; it answers a listed reader's service-account token alone.
	"GET /api/v2/access/projects/{key}/repositories": "a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names, which the probe's person is not",
	// Served at /api/v2 alone; it answers a configured read-only broker service alone.
	"GET /api/v2/projects/{key}/exclusion-roster": "a configured read-only broker service, which the probe's person is not",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/projects": {
		{Name: "a key that is no project key", Change: refusalBody("key", "lower"), Code: apicode.InvalidProject},
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	{route: "GET /api/v2/access/projects/{key}/repositories", class: noVersion, handler: "(*server).getProjectRepositories"},
	{route: "GET /api/v2/projects", class: noVersion, handler: "(*server).listProjectsV2"},
	{route: "GET /api/v2/projects/{key}/controller", class: noVersion, handler: "(*server).getProjectController"},
	// Reads projects, project_access, access_group_members and people (projectExclusionRosterSQL).
	{route: "GET /api/v2/projects/{key}/exclusion-roster", class: noVersion, handler: "(*server).getProjectExclusionRoster"},
})

var _ = AddTourSteps("misc-projects", miscProjectsTourSteps)

// miscProjectsTourSteps are the route tour's steps of a project's repositories, as their reader reads
// them, and of its exclusion roster, as its configured read-only service reads it.
func miscProjectsTourSteps() []tourStep {
	return []tourStep{
		{
			// The service-account token of the reader the tour's server lists reads the repositories
			// of a project of its own.
			Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					As:   tourBearer(tour.serviceTokens.mintAs(t, projectRepositoryReader)),
				}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				createTestProject(t, tour.handler, tourExclusionProject)
				caller := newBrokerCaller(t)
				token := "a-tour-roster-token-" + uuid.NewString()
				answer := readOnlyToken(caller.jkt)
				answer.Service, answer.Session = tourExclusionService, tourExclusionService
				tour.brokerTokens.Says(token, answer)
				return tourRequest{Path: map[string]string{"key": tourExclusionProject}, As: tourCaller{Token: token, Broker: caller}}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOROSTER", Code: apicode.ProjectNotFound}},
		},
	}
}

var _ = AddTourSteps("projects", projectsTourSteps)

// projectsTourSteps are the route tour's steps of the project routes: each route, the project list
// with its default assignees, and the project patch of its gated steps alone by the deployment's
// daemon, of its default repository alone, and of its proven-sessions setting on by the
// deployment's daemon and off by a person.
func projectsTourSteps() []tourStep {
	alice := tourPerson("alice")
	projectMissing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.project(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/projects", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.project(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects", Name: "with their default assignees", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.project(t)
				return tourRequest{Query: url.Values{"include": {"default_assignee"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/projects", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"key": fmt.Sprintf("NEW%d", tour.keys.Add(1)), "name": "A project the tour creates"}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Status: http.StatusOK,
			Setup:   onProject(nil, map[string]any{"default_assignee": "alice", "gated_steps": []string{"spec"}}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its gated steps, by the deployment's daemon",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					Body: map[string]any{
						"gated_steps": []string{"decisions", "spec"},
						"actor":       map[string]any{"kind": "session", "id": tourSession},
					},
					As: tourBearer("agent-token"),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its default repository",
			Status:  http.StatusOK,
			Setup:   onProject(nil, map[string]any{"default_repository": "Tour/Default-Repository.git"}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting on, by the deployment's daemon",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					Body: map[string]any{
						"proven_sessions": true,
						"actor":           map[string]any{"kind": "session", "id": tourSession},
					},
					As: tourBearer("agent-token"),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting off, by a person",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := tour.project(t)
				if on := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", nil, "alice"); on.Code != http.StatusOK {
					t.Fatalf("turn %s's proven-sessions setting on: %d %s", key, on.Code, on.Body.String())
				}
				return tourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"proven_sessions": false}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/controller", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/controller", Name: "clear by a person", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"session": nil}), Missing: projectMissing,
		},
	}
}
