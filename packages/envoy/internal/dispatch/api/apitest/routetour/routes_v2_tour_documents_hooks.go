//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("documents", documentsTourSteps) }

func documentsTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	documentMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	projectMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onSpec := func(query url.Values, body func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			request := testserver.TourRequest{Path: map[string]string{"id": issue.Document}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	onProjectDocument := func(query url.Values, body any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": tour.Document(t)}, Query: query, Body: body, As: alice}
		}
	}
	agentFiles := func(query func(slug string) url.Values) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			session := "session-tour-files-" + uuid.NewString()[:8]
			file := tour.AgentFile(t, session)
			return testserver.TourRequest{Path: map[string]string{"session_id": session}, Query: query(file.Slug), As: alice}
		}
	}
	upload := func(name string) apitest.TourUpload {
		return apitest.TourUpload{
			Fields: map[string]string{"name": name}, Filename: name, ContentType: "text/plain", Content: []byte("A file the tour uploads.\n"),
		}
	}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Status: http.StatusOK, Unowned: true,
			Setup: agentFiles(func(string) url.Values { return nil }),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/artifacts", Name: "one file by its slug", Status: http.StatusOK, Unowned: true,
			Setup: agentFiles(func(slug string) url.Values { return url.Values{"slug": {slug}} }),
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Status: http.StatusCreated, Unowned: true,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"session_id": "session-tour-files-" + uuid.NewString()[:8]},
					Body: upload("tour-report.txt"), As: alice,
				}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour scratch notes")
				testserver.AwaitSettled(t, tour.Database, document.ID)
				return testserver.TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour deleted notes")
				testserver.AwaitSettled(t, tour.Database, document.ID)
				apitest.MarkDeleted(t, tour.Database, document.ID, 1)
				return testserver.TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Name: "a live document", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour live notes")
				testserver.AwaitSettled(t, tour.Database, document.ID)
				return testserver.TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Name: "with its text and its blocks", Status: http.StatusOK,
			Setup: onSpec(url.Values{"include": {"text,blocks"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Name: "a file of an agent's conversation", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				file := tour.AgentFile(t, "session-tour-files-"+uuid.NewString()[:8])
				return testserver.TourRequest{Path: map[string]string{"id": file.ID}, Query: url.Values{"include": {"text"}}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}", Name: "a version with its text and its blocks", Status: http.StatusOK,
			Setup: onSpec(url.Values{"version": {"1"}, "include": {"text,blocks"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/artifacts/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.IssueDocument(t, tour.Issue(t).Key, "Tour notes.md", "# Notes\n\nWhat the tour saw.\n")
				return testserver.TourRequest{Path: map[string]string{"id": document.ID}, Body: map[string]any{"name": "Tour notes, renamed.md"}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
				return map[string]any{"summary": "The tour asks for the spec's approval."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.Document(t)
				tour.DocumentAsk(t, document)
				return testserver.TourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Name: "the open ones, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.Document(t)
				tour.DocumentAsk(t, document)
				return testserver.TourRequest{
					Path: map[string]string{"id": document}, Query: url.Values{"state": {"open"}, "include": {"thread,mark"}}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/asks", Status: http.StatusCreated,
			Setup:   onProjectDocument(nil, map[string]any{"question": "Does the tour ask on a document?"}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/blocks/{block_id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.TourRequest{Path: map[string]string{"id": issue.Document, "block_id": tour.FirstBlock(t, issue.Document)}, As: alice}
			},
			Missing: append([]testserver.TourMissing{{Param: "block_id", Value: "no-such-block", Code: apicode.BlockNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/changes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				key, name := tour.Issue(t).Key, "Tour changes "+uuid.NewString()[:8]+".md"
				document := tour.IssueDocument(t, key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote first.\n")
				apitest.UploadDocument(t, tour.Handler, "/api/v1/issues/"+key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote next.\n")
				testserver.AwaitSettled(t, tour.Database, document.ID)
				return testserver.TourRequest{
					Path: map[string]string{"id": document.ID}, Query: url.Values{"version_from": {"1"}, "version_to": {"2"}}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.Document(t)
				tour.DocumentComment(t, document)
				return testserver.TourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Status: http.StatusCreated,
			Setup:   onProjectDocument(nil, map[string]any{"body": "A comment the tour leaves on a document."}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Status: http.StatusOK,
			Setup: onSpec(nil, func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
				return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/plan-reviews", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				plan := tour.IssueDocument(t, tour.Issue(t).Key, "plan.md", "# Plan\n\nThe tour's plan.\n")
				return testserver.TourRequest{
					Path: map[string]string{"id": plan.ID}, Body: map[string]any{"version": tour.LatestVersion(t, plan.ID)}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"id": tour.UnloadableDocument(t)}, Body: map[string]any{}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Status: http.StatusOK,
			Setup: onProjectDocument(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Name: "what it cites", Status: http.StatusOK,
			Setup: onProjectDocument(url.Values{"direction": {"out"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/reviews", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
				return map[string]any{"state": "approved"}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "guarded by the version read", Status: http.StatusCreated,
			Setup: onSpec(nil, func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) any {
				return map[string]any{"state": "changes_requested", "reason": "The tour wants more.", "version": tour.LatestVersion(t, issue.Document)}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/spec-form", Status: http.StatusOK,
			Setup: onSpec(url.Values{"version": {"1"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.Document(t)
				tour.SubscribeToDocument(t, document)
				return testserver.TourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}/subscribers/{session_id}", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				document := tour.Document(t)
				return testserver.TourRequest{Path: map[string]string{"id": document, "session_id": tour.SubscribeToDocument(t, document)}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions", Status: http.StatusOK,
			Setup: onSpec(nil, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions", Name: "newest first, a page of one", Status: http.StatusOK,
			Setup: onSpec(url.Values{"sort": {"-number"}, "limit": {"1"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/versions", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
				return map[string]any{"summary": "The version the tour names."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Status: http.StatusOK,
			Setup:   tourVersion(nil),
			Missing: append([]testserver.TourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "its Markdown, downloaded", Status: http.StatusOK,
			Setup:   tourVersion(url.Values{"download": {"true"}}),
			Missing: append([]testserver.TourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "a file's bytes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				file := tour.IssueFile(t, tour.Issue(t).Key)
				return testserver.TourRequest{Path: map[string]string{"id": file.ID, "number": "1"}, As: alice}
			},
			Missing: append([]testserver.TourMissing{{Param: "number", Value: "2", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Name: "the spec by its slug, with its text and its blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"slug": {tour.SlugOf(t, issue.Document)}, "include": {"text,blocks"}},
					As:    alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Issue(t).Key},
					Body: map[string]any{"name": "tour-findings.md", "content": "# Findings\n\nWhat the tour found.\n"}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Name: "a file", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Body: upload("tour-log.txt"), As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				project := tour.Project(t)
				testserver.CreateProjectDocument(t, tour.Handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return testserver.TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Name: "its own document by its slug, with its text", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				project := tour.Project(t)
				document := testserver.CreateProjectDocument(t, tour.Handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return testserver.TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"issue": {"none"}, "slug": {document.Slug}, "include": {"text"}},
					As:    alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					Body: map[string]any{"name": "tour-design.md", "content": "# Design\n\nThe tour's design.\n"}, As: alice,
				}
			},
			Missing: projectMissing,
		},
	}
}

func tourVersion(query url.Values) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		issue := tour.Issue(t)
		number := strconv.Itoa(tour.LatestVersion(t, issue.Document))
		return testserver.TourRequest{Path: map[string]string{"id": issue.Document, "number": number}, Query: query, As: testserver.TourPerson("alice")}
	}
}
