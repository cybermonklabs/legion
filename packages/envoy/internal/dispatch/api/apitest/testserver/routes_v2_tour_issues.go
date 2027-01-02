//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func init() { addTourSteps("issues", issuesTourSteps) }

func issuesTourSteps() []TourStep {
	alice := TourPerson("alice")
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	onIssue := func(query url.Values, body func(*testing.T, *RouteTour, apitest.TourIssue) any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			request := TourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	createMilestone := map[string]any{
		"milestones": map[string]any{DriveMilestoneID: map[string]any{"name": "First evaluation"}},
	}
	seedMilestone := func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, createMilestone, "alice")
		apitest.WantStatus(t, "store a milestone", response, http.StatusOK)
	}
	onIssueCitingADocument := func(t *testing.T, tour *RouteTour) TourRequest {
		issue, project := tour.Issue(t), tour.Project(t)
		cited := CreateProjectDocument(t, tour.Handler, project, "Tour cited notes.md", "# Cited\n\nWhat the issue cites.\n")
		apitest.CreateReferenceAPIComment(t, tour.Handler, issue.Key, "dispatch://"+project+"/artifact/"+cited.Slug)
		return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
	}
	withChecks := func(query url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			tour.Result(t, issue)
			return TourRequest{Path: map[string]string{"key": issue.Key}, Query: query, As: alice}
		}
	}
	recordsResult := func(t *testing.T, tour *RouteTour) TourRequest {
		issue := tour.Issue(t)
		tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
		return TourRequest{Path: map[string]string{"key": issue.Key}, Body: apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil), As: alice}
	}
	carriesResult := func(t *testing.T, tour *RouteTour) TourRequest {
		issue := tour.Issue(t)
		tour.Result(t, issue)
		repo := "example-org/" + strings.ToLower(issue.Key)
		apitest.StoreHead(t, tour.Database, repo, 70, apitest.FormerB, "open", issue.Key, time.Now())
		apitest.SeedExec(t, tour.Database, "the prior pull request head", `
			insert into pull_request_former_heads (repo, number, head_sha, event_at)
			values ($1, 70, $2, now())
		`, repo, apitest.HeadCommit)
		return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice, Body: map[string]any{
			"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.HeadCommit, "reason": "The pass still holds.",
		}}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"project": {tour.ProjectOf(t, tour.Issue(t))}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "across projects, every filter", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{
					"project": {tour.ProjectOf(t, tour.Issue(t)), tour.Project(t)}, "status": {"backlog", "doing"},
					"label": {"tour"}, "priority": {"1", "none"}, "advances": {"none"}, "open": {"true"}, "moved": {"true"},
					"updated_from": {"2026-01-01T00:00:00Z"}, "updated_to": {"2099-01-01T00:00:00Z"},
					"closed_from": {"2026-01-01T00:00:00Z"}, "closed_to": {"2099-01-01T00:00:00Z"},
					"limit": {"10"}, "offset": {"0"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "the caller's pins", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"pinned": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "by an issue reference", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"ref": {tour.Issue(t).Key}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "cut after the route_status filter", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"route_status": {"unknown"}, "limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "a first page that keeps a continuation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.ProjectOf(t, tour.Issue(t))
				tour.IssueIn(t, project)
				return TourRequest{Query: url.Values{"project": {project}, "limit": {"1"}, "continuation": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "a later page by its page_token", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.ProjectOf(t, tour.Issue(t))
				tour.IssueIn(t, project)
				first := TourRequest{Query: url.Values{"project": {project}, "limit": {"1"}, "continuation": {"true"}}, As: alice}
				token, _ := tour.ContinuedPageToken(t, "/issues", first)
				return TourRequest{Query: url.Values{"project": {project}, "limit": {"1"}, "page_token": {token}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues", Name: "include=steps,plan_facts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WritePlan(t, issue, uuid.NewString(), apitest.TourDefaultPlan())
				tour.WriteStep(t, issue, uuid.NewString(), apitest.TourStepStart())
				return TourRequest{Query: url.Values{"project": {tour.ProjectOf(t, issue)}, "include": {"steps,plan_facts"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/issues", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"project": tour.Project(t), "title": "An issue the tour creates"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/issues", Name: "an import of a reference already imported", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project, repo := tour.repository(t)
				body := map[string]any{"project": project, "external": repo + "#7", "title": "An issue the tour imports"}
				imported := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", body, "alice")
				if imported.Code != http.StatusCreated {
					t.Fatalf("import %s#7: %d %s", repo, imported.Code, imported.Body.String())
				}
				AwaitSettled(t, tour.Database, apitest.DecodeBody[apitest.TourIssue](t, imported).Document)
				return TourRequest{Body: body, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/issues", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, tour.Issue(t))}, As: alice}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/issues", Name: "a first page that keeps a continuation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.ProjectOf(t, tour.Issue(t))
				tour.IssueIn(t, project)
				return TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"limit": {"1"}, "continuation": {"true"}},
					As:    alice,
				}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/issues", Name: "a later page by its page_token", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.ProjectOf(t, tour.Issue(t))
				tour.IssueIn(t, project)
				first := TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"limit": {"1"}, "continuation": {"true"}},
					As:    alice,
				}
				token, _ := tour.ContinuedPageToken(t, "/projects/{key}/issues", first)
				return TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"limit": {"1"}, "page_token": {token}},
					As:    alice,
				}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/issues", Name: "include=steps,plan_facts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.WritePlan(t, issue, uuid.NewString(), apitest.TourDefaultPlan())
				tour.WriteStep(t, issue, uuid.NewString(), apitest.TourStepStart())
				return TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, issue)}, Query: url.Values{"include": {"steps,plan_facts"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/labels", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.ProjectOf(t, tour.Issue(t))}, As: alice}
			},
			Missing: []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/map", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/tree", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/pull-requests", Status: http.StatusOK,
			Setup: onIssue(url.Values{"limit": {"2"}, "offset": {"0"}}, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "its own row alone, with exclude=artifacts", Status: http.StatusOK,
			Setup: onIssue(url.Values{"exclude": {"artifacts"}}, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "with every include", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Ask(t, issue)
				return TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"include": {"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,pull_request,approval_gate,conversation_nodes"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "with the Legion state its daemon recorded", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.legionState(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{"include": {"legion"}}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}", Name: "with its milestones", Status: http.StatusOK, Missing: issueMissing,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				seedMilestone(t, tour, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{"include": {"milestones"}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Status: http.StatusOK,
			Setup: onIssue(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any {
				return map[string]any{"title": "The tour renamed this issue", "labels_add": []string{"tour"}}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "a milestone recorded", Status: http.StatusOK, Missing: issueMissing,
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidBody,
			Setup: onIssue(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any { return createMilestone }),
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "a milestone removed", Status: http.StatusOK, Missing: issueMissing,
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidBody,
			Setup: onIssue(nil, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) any {
				seedMilestone(t, tour, issue)
				return map[string]any{"milestones": map[string]any{DriveMilestoneID: nil}}
			}),
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "its design gates alone", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				request := OutageByItsDaemon(t, tour, tour.ProjectOf(t, issue), map[string]any{
					"design_gates": []map[string]string{{"step": "spec", "artifact_id": issue.Document}},
				})
				request.Path["key"] = issue.Key
				return request
			},
			Missing: []TourMissing{{
				Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound,
				As: func(*testing.T, *RouteTour, string) TourCaller { return alice },
			}},
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "a blocked-by link added", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *RouteTour, _ apitest.TourIssue) any {
				return map[string]any{"needs_add": []string{tour.Issue(t).Key}}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "move open descendants", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) any {
				TourStatusChild(t, tour, issue)
				return map[string]any{"status": "in_progress", "include_children": true}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/issues/{key}", Name: "preview open descendant moves", Status: http.StatusOK,
			Setup: onIssue(nil, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) any {
				TourStatusChild(t, tour, issue)
				return map[string]any{"status": "in_progress", "include_children": true, "dry_run": true}
			}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/issues/{key}/claim", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Claim(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/claim", Status: http.StatusOK,
			Setup:   onIssue(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any { return map[string]any{} }),
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/collaborators", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/coverage", Status: http.StatusOK,
			Setup: onIssue(nil, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Decision(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "with the spec's open questions", Status: http.StatusOK,
			Setup: onIssue(url.Values{"include": {"open_questions"}}, nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/decisions", Name: "with the entries that shaped the spec", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Decision(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{"include": {"entries"}, "view": {"spec-marks"}}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/decisions/{block_id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				block, sum := tour.Decision(t, issue)
				return TourRequest{
					Path: map[string]string{"key": issue.Key, "block_id": block},
					Body: map[string]any{"state": "kept", "text_sha256": sum}, As: alice,
				}
			},
			Missing: append([]TourMissing{{Param: "block_id", Value: "b-nope-404", Code: apicode.BlockNotFound}}, issueMissing...),
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/notice-comments", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				project := tour.ProjectOf(t, issue)
				request := OutageByItsDaemon(t, tour, project, map[string]any{
					"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": apitest.DaemonSessionOf(project),
				})
				request.Path = map[string]string{"key": issue.Key}
				return request
			},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/references", Status: http.StatusOK,
			Setup: onIssueCitingADocument, Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/reference-summary", Status: http.StatusOK,
			Setup: onIssueCitingADocument, Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/checks", Status: http.StatusOK,
			Setup: withChecks(nil), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/checks", Name: "compared with the commit at names", Status: http.StatusOK,
			Setup: withChecks(url.Values{"at": {apitest.HeadCommit}}), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/checks", Name: "with the standing results alone", Status: http.StatusOK,
			Setup: withChecks(url.Values{"results": {"standing"}, "comparisons": {"none"}}), Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/result-carries", Status: http.StatusCreated,
			Setup: carriesResult, Missing: issueMissing,
			RefusesUndeclared: true, UndeclaredCode: apicode.ResultInput,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/result-carries/dry-run", Status: http.StatusOK,
			Setup: carriesResult, Missing: issueMissing,
			RefusesUndeclared: true, UndeclaredCode: apicode.ResultInput,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/results", Status: http.StatusCreated,
			Setup: recordsResult, Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Status: http.StatusOK,
			Setup: recordsResult, Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/subscribers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.SubscribeToIssue(t, issue.Key)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				return TourRequest{Path: map[string]string{"key": issue.Key, "session_id": tour.SubscribeToIssue(t, issue.Key)}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/subscribers/{session_id}/github-unsubscribe", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				const topic = "notifications.github.example.widgets.pr.12.>"
				session := tour.subscriber(t, tour.ProjectOf(t, issue), topic)
				return TourRequest{
					Path: map[string]string{"key": issue.Key, "session_id": session},
					Body: map[string]any{"topics": []string{topic}},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/results/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.Result(t, tour.Issue(t))},
					Body: map[string]any{"state": "retracted", "reason": "The tour ran it at the wrong commit."}, As: alice,
				}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ResultNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/results/{id}/supersession", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				repo := tour.ArchitectureRepo(t)
				project, _, _ := strings.Cut(issue.Key, "-")
				SetDefaultRepository(t, tour.Handler, project, repo)
				tour.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+apitest.ShaOne, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]string{"sha": apitest.ShaOne})
				})
				tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
				earlier := apitest.RecordBranchResultAsPerson(t, tour.Handler, issue.Key, "bob",
					apitest.ResultBody("k1", "pass", apitest.ShaOne, map[string]any{"run_branch": "main"}))
				later := apitest.RecordBranchResultAsPerson(t, tour.Handler, issue.Key, "bob",
					apitest.ResultBody("k1", "pass", apitest.ShaOne, map[string]any{"run_branch": "main", "observed": "The replay also passed."}))
				return TourRequest{
					Path: map[string]string{"id": later.ID},
					Body: apitest.SupersessionBody(earlier.ID, "A clean environment confirmed the outcome."),
					As:   alice,
				}
			},
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ResultNotFound}},
		},
	}
}

func (tour *RouteTour) ProjectOf(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	var project string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, issue.Key).Scan(&project); err != nil {
		t.Fatalf("read the project of %s: %v", issue.Key, err)
	}
	return project
}

func (tour *RouteTour) IssueIn(t *testing.T, project string) apitest.TourIssue {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "A second toured issue", "spec": "# Spec\n\nAnother passage the tour reads.", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: %d %s", project, created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	AwaitSettled(t, tour.Database, issue.Document)
	return issue
}

func (tour *RouteTour) ContinuedPageToken(t *testing.T, pattern string, first TourRequest) (string, uuid.UUID) {
	t.Helper()
	route := tour.RequireMounted(t, http.MethodGet, pattern)
	resp := tour.Send(t, route, first, "")
	if resp.Code != http.StatusOK {
		t.Fatalf("first page of %s: answered %d %s, want 200", pattern, resp.Code, resp.Body.String())
	}
	_, token := apitest.NextLinkOf(t, resp)
	return token.Encode(), token.ID
}

func (tour *RouteTour) legionState(t *testing.T, issue apitest.TourIssue) {
	t.Helper()
	project := tour.ProjectOf(t, issue)
	apitest.NameLegionDaemon(t, tour.Handler, project, "http://legion-tour.example:13370")
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	for field, value := range map[string]string{
		legion.FieldPhase:                     `"awaiting_person"`,
		legion.FieldSlot:                      `0`,
		legion.ClaimFieldPrefix + "architect": `"working"`,
		legion.ClaimFieldPrefix + "planner":   `"idle"`,
		legion.FieldWaitingOn:                 `{"kind":"ask","ask":"6f1c0f8e-3d4b-4a8e-9f51-2b7c1d9e0a11","since":"2026-11-20T08:30:00Z"}`,
	} {
		apitest.SeedLegionObservation(t, tour.Database, project, issue.Key, field, value, at)
	}
	apitest.SeedLegionObservation(t, tour.Database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["`+
		issue.Key+`"], "waiting": ["`+project+`-7", "`+issue.Key+`"], "blocked": [{"issue": "`+issue.Key+`", "blockedBy": ["`+
		project+`-9"]}]}`, at)
	apitest.SeedLegionRead(t, tour.Database, project, at, "")
}

func TourStatusChild(t *testing.T, tour *RouteTour, parent apitest.TourIssue) {
	t.Helper()
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": tour.ProjectOf(t, parent), "parent": parent.Key, "title": "A descendant to move with its parent",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create a child of %s: %d %s", parent.Key, response.Code, response.Body.String())
	}
	AwaitSettled(t, tour.Database, apitest.DecodeBody[apitest.TourIssue](t, response).Document)
}

func (tour *RouteTour) Claim(t *testing.T, issue apitest.TourIssue) {
	t.Helper()
	apitest.ClaimIssue(t, tour.Handler, issue.Key, map[string]any{}, "alice")
}

func (tour *RouteTour) Decision(t *testing.T, issue apitest.TourIssue) (block, sum string) {
	t.Helper()
	tour.IssueDocument(t, issue.Key, "choices.md", ":::decision{#keep-the-tour-short}\nThe tour reads one decision and keeps it.\n:::\n")
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the decisions of %s: %d %s", issue.Key, read.Code, read.Body.String())
	}
	decisions := apitest.DecodeBody[nodes.IssueDecisionsForTest](t, read).Decisions
	if len(decisions) != 1 {
		t.Fatalf("the decisions of %s are %+v, want the one the tour wrote", issue.Key, decisions)
	}
	return decisions[0].BlockID, decisions[0].TextSHA256
}

func (tour *RouteTour) Result(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.IssueDocument(t, issue.Key, "verification.md", apitest.TourChecks)
	recorded := RecordResult(t, tour.Handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result on %s: %d %s", issue.Key, recorded.Code, recorded.Body.String())
	}
	return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result.ID
}

func (tour *RouteTour) SubscribeToIssue(t *testing.T, key string) string {
	t.Helper()
	project, named := contracts.IssueProject(key)
	if !named {
		t.Fatalf("%s is no issue key", key)
	}
	return tour.subscriber(t, project, contracts.LegacyDispatchIssueSubject(key, ">"))
}

func (tour *RouteTour) subscriber(t *testing.T, project, topic string) string {
	t.Helper()
	session := "session-tour-subscriber-" + uuid.NewString()[:8]
	tour.Set(t, sidebyside.State{Interests: &sidebyside.Interests{Session: session, Topics: []string{topic}}})
	apitest.SeedExec(t, tour.Database, "record "+session+" in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	return session
}
