//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func init() { addTourSteps("projects", projectsTourSteps) }

func projectsTourSteps() []TourStep {
	alice := TourPerson("alice")
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	priorityMissing := []TourMissing{{Param: "id", Value: "no-such-priority", Code: apicode.PriorityNotFound}}
	onProject := func(query url.Values, body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"key": tour.Project(t)}, Query: query, Body: body, As: alice}
		}
	}
	onSource := func(source func(*RouteTour, *testing.T) (project, repo string), body func(repo string) any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			project, repo := source(tour, t)
			owner, name, _ := strings.Cut(repo, "/")
			request := TourRequest{Path: map[string]string{"key": project, "owner": owner, "repo": name}, As: alice}
			if body != nil {
				request.Body = body(repo)
			}
			return request
		}
	}
	putSource := func(t *testing.T, tour *RouteTour) TourRequest {
		owner, name, _ := strings.Cut(tour.ArchitectureRepo(t), "/")
		return TourRequest{
			Path: map[string]string{"key": tour.Project(t), "owner": owner, "repo": name},
			Body: map[string]any{"branch": "main"}, As: alice,
		}
	}
	sourceMissing := []TourMissing{
		projectMissing[0],
		{Param: "owner", Value: "no-such-owner", Code: apicode.SourceNotFound},
		{Param: "repo", Value: "no-such-source", Code: apicode.SourceNotFound},
	}
	clearPublishedController := func(t *testing.T, tour *RouteTour) TourRequest {
		key := tour.Project(t)
		apitest.SeedExec(t, tour.Database, "the controller of "+key, `insert into project_controllers (project_key, session, status_session, written_at)
			values ($1, $2, $2, now())`, key, apitest.TourSession)
		return TourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"session": nil}, As: alice}
	}
	notInstalled := func(*testing.T, *RouteTour) TourRequest {
		return TourRequest{Path: map[string]string{"owner": "tour", "repo": "not-installed"}, As: alice}
	}
	onPriority := func(body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": tour.Priority(t)}, Body: body, As: alice}
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.Project(t)
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects", Name: "with their default assignees", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.Project(t)
				return TourRequest{Query: url.Values{"include": {"default_assignee"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/projects", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"key": fmt.Sprintf("NEW%d", tour.Keys.Add(1)), "name": "A project the tour creates"}, As: alice}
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					Body: map[string]any{
						"gated_steps": []string{"decisions", "spec"},
						"actor":       map[string]any{"kind": "session", "id": apitest.TourSession},
					},
					As: TourBearer("agent-token"),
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
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting on, by a person",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					Body: map[string]any{"proven_sessions": true},
					As:   alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/projects/{key}", Name: "its proven-sessions setting off, by a person",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.Project(t)
				if on := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/projects/"+key, map[string]any{"proven_sessions": true}, "alice"); on.Code != http.StatusOK {
					t.Fatalf("turn %s's proven-sessions setting on: %d %s", key, on.Code, on.Body.String())
				}
				return TourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"proven_sessions": false}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/controller", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/rank-order", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/work", Internal: true, Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/work", Internal: true, Name: "an order that cannot be read", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				tour.blockEachOther(t, tour.IssueIn(t, project).Key, tour.IssueIn(t, project).Key)
				return TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/controller", Name: "clear by a person", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := onProject(nil, map[string]any{"session": nil})(t, tour)
				apitest.SeedExec(t, tour.Database, "a controller that the step clears", `insert into project_controllers
					(project_key, session, written_at) values ($1, 'tour-controller', now())`, request.Path["key"])
				return request
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/controller", Name: "clear of a published controller", Status: http.StatusOK,
			Setup: clearPublishedController, Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/controller", Internal: true, Status: http.StatusOK,
			Setup: clearPublishedController, Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/architecture", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, _ := tour.ArchitectureSource(t)
				return TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/architecture-sources", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, _ := tour.ArchitectureSource(t)
				return TourRequest{Path: map[string]string{"key": project}, Query: url.Values{"limit": {"1"}}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Status: http.StatusNoContent,
			Setup: onSource((*RouteTour).ArchitectureSource, nil), Missing: sourceMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/architecture-sources/{owner}/{repo}", Status: http.StatusOK,
			Setup: putSource, Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/spec-sources", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, _ := tour.SpecSource(t)
				return TourRequest{Path: map[string]string{"key": project}, Query: url.Values{"limit": {"1"}}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Status: http.StatusNoContent,
			Setup: onSource((*RouteTour).SpecSource, nil), Missing: sourceMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Status: http.StatusOK,
			Setup: putSource, Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Status: http.StatusOK,
			Setup:   onSource((*RouteTour).ArchitectureSource, func(repo string) any { return map[string]any{"repos": []string{repo}} }),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Name: "every source", Status: http.StatusOK,
			Setup:   onSource((*RouteTour).ArchitectureSource, func(string) any { return map[string]any{} }),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Name: "one source that GitHub grants", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, repo := tour.Project(t), tour.grantedRepo(t)
				PutSource(t, tour.Handler, project, repo, "main")
				return TourRequest{Path: map[string]string{"key": project}, Body: map[string]any{"repos": []string{repo}}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				returned := apitest.SeedLegionIssue(t, tour.Database, project, 1, "Returned issue holding a slot", "b", nil, "")
				starting := apitest.SeedLegionIssue(t, tour.Database, project, 2, "Starting issue waiting for a slot", "a", nil, "")
				return TourRequest{
					Path: map[string]string{"key": project},
					Body: issueswire.DeliveryRankRequest{
						Returned: []string{returned},
						Starting: []string{starting},
						Holding:  []string{returned},
						Waiting:  []string{starting},
					},
					As: alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/related-searches", Status: http.StatusOK,
			Setup:   onProject(nil, map[string]any{"title": "Astrolabe calibration", "text": "The tour searches for its words."}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/related-searches", Name: "with the other projects' questions",
			Status:  http.StatusOK,
			Setup:   onProject(url.Values{"include": {"other_projects"}}, map[string]any{"title": "Astrolabe calibration", "keywords_only": true}),
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/near-copy-checks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, _ := tour.NearCopyCheck(t)
				return TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"from": {"2026-01-01T00:00:00Z"}, "to": {"2099-01-01T00:00:00Z"}, "limit": {"10"}}, As: alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/near-copy-checks/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				_, id := tour.NearCopyCheck(t)
				return TourRequest{Path: map[string]string{"id": id}, As: alice}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.NearCopyCheckNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/app-installation", Status: http.StatusOK,
			Setup: notInstalled,
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}", Internal: true, Status: http.StatusOK,
			Setup: notInstalled,
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/forward-merge", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"owner": "tour", "repo": "widgets"},
					Query: url.Values{
						"base": {"main"},
						"from": {"1111111111111111111111111111111111111111"},
						"to":   {"2222222222222222222222222222222222222222"},
					},
					As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/priorities", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.Priority(t)
				return TourRequest{Query: url.Values{"include": {"fault_issues"}, "project": {tour.Project(t)}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/priorities", Name: "the counts alone", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"0"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/priorities", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"title": fmt.Sprintf("A priority the tour writes %d", tour.Keys.Add(1))}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/priorities/{id}", Status: http.StatusNoContent,
			Setup: onPriority(nil), Missing: priorityMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/priorities/{id}", Status: http.StatusOK,
			Setup:   onPriority(map[string]any{"title": "The tour renamed this priority", "owner": "alice"}),
			Missing: priorityMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/priorities/{id}/acts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.Priority(t)}, Query: url.Values{"sort": {"at"}}, As: alice}
			},
			Missing: priorityMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/settings/new-issue", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: alice} },
		},
		{
			Method: http.MethodPut, Pattern: "/settings/new-issue", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"label": "tour", "session": ""}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/settings/new-issue", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				set := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/settings/new-issue",
					map[string]any{"label": "tour", "session": ""}, "alice")
				if set.Code != http.StatusOK {
					t.Fatalf("set new-issue defaults: %d %s", set.Code, set.Body.String())
				}
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/settings/credential-broker", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/settings/text-model", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/related-check-stats", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{
					"project": {tour.Project(t), tour.Project(t)}, "source_kind": {"issue"},
					"from": {"2026-01-01T00:00:00Z"}, "to": {"2099-01-01T00:00:00Z"},
				}, As: alice}
			},
		},
	}
}

func (tour *RouteTour) grantedRepo(t *testing.T) string {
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

func (tour *RouteTour) repository(t *testing.T) (project, repo string) {
	t.Helper()
	project, repo = tour.Project(t), "tour/mapped-"+uuid.NewString()[:8]
	if _, err := tour.Database.Pool.Exec(t.Context(), `
		insert into repo_projects (repo, project, is_default, created_by) values ($1, $2, false, '{"kind":"user","id":"alice"}')
	`, repo, project); err != nil {
		t.Fatalf("store the mapping of %s to %s: %v", repo, project, err)
	}
	return project, repo
}

func (tour *RouteTour) blockEachOther(t *testing.T, first, second string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), tour.Database.Pool, func(tx pgx.Tx) error {
		for _, lock := range []advisorystore.Take{
			advisorystore.LockDeploymentIssueDependencies(advisorystore.Shared),
			advisorystore.LockDependencyTree(first, advisorystore.Exclusive),
			advisorystore.LockDependencyTree(second, advisorystore.Exclusive),
		} {
			if _, err := lock.Exec(t.Context(), tx); err != nil {
				return err
			}
		}
		_, err := tx.Exec(t.Context(),
			`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2), ($2, 'blocked_by', $1)`, first, second)
		return err
	})
	if err != nil {
		t.Fatalf("make %s and %s block each other: %v", first, second, err)
	}
}
