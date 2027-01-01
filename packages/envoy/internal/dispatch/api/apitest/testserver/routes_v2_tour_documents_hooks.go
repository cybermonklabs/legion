//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func init() { addTourSteps("documents", documentsTourSteps) }

func documentsTourSteps() []TourStep {
	alice := TourPerson("alice")
	documentMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onSpec := func(query url.Values, body func(*testing.T, *RouteTour, apitest.TourIssue) any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			request := TourRequest{Path: map[string]string{"id": issue.Document}, Query: query, As: alice}
			if body != nil {
				request.Body = body(t, tour, issue)
			}
			return request
		}
	}
	onProjectDocument := func(query url.Values, body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": tour.Document(t)}, Query: query, Body: body, As: alice}
		}
	}
	agentFiles := func(query func(slug string) url.Values) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			session := "session-tour-files-" + uuid.NewString()[:8]
			file := tour.AgentFile(t, session)
			return TourRequest{Path: map[string]string{"session_id": session}, Query: query(file.Slug), As: alice}
		}
	}
	upload := func(name string) apitest.TourUpload {
		return apitest.TourUpload{
			Fields: map[string]string{"name": name}, Filename: name, ContentType: "text/plain", Content: []byte("A file the tour uploads.\n"),
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"issue": {tour.Issue(t).Key}, "include": {"text,blocks"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts", Name: "a project's own", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				CreateProjectDocument(t, tour.Handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return TourRequest{Query: url.Values{"project": {project}, "issue": {"none"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts", Name: "a conversation's", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				session := "session-tour-files-" + uuid.NewString()[:8]
				tour.AgentFile(t, session)
				return TourRequest{Query: url.Values{"agent": {session}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts", Name: "the named ones", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"ids": {tour.Issue(t).Document + "," + tour.Document(t)}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Query: url.Values{"issue": {tour.Issue(t).Key}},
					Body:  map[string]any{"name": "tour-findings.md", "content": "# Findings\n\nWhat the tour found.\n"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts", Name: "to a project", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Query: url.Values{"project": {tour.Project(t)}},
					Body:  map[string]any{"name": "tour-design.md", "content": "# Design\n\nThe tour's design.\n"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts", Name: "a file to a conversation", Status: http.StatusCreated, Unowned: true,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"agent": {"session-tour-files-" + uuid.NewString()[:8]}}, Body: upload("tour-report.txt"), As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts", Name: "a dry run", Status: http.StatusOK, Unowned: true,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"dry_run": {"true"}}, Body: map[string]any{"content": "1. one\n1. two\n"}, As: alice}
			},
		},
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": "session-tour-files-" + uuid.NewString()[:8]},
					Body: upload("tour-report.txt"), As: alice,
				}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour scratch notes")
				AwaitSettled(t, tour.Database, document.ID)
				return TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour deleted notes")
				AwaitSettled(t, tour.Database, document.ID)
				apitest.MarkDeleted(t, tour.Database, document.ID, 1)
				return TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Name: "a live document", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := apitest.EmptyDocument(t, tour.Handler, tour.Issue(t).Key, "Tour live notes")
				AwaitSettled(t, tour.Database, document.ID)
				return TourRequest{Path: map[string]string{"id": document.ID}, As: alice}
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				file := tour.AgentFile(t, "session-tour-files-"+uuid.NewString()[:8])
				return TourRequest{Path: map[string]string{"id": file.ID}, Query: url.Values{"include": {"text"}}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/artifacts/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.IssueDocument(t, tour.Issue(t).Key, "Tour notes.md", "# Notes\n\nWhat the tour saw.\n")
				return TourRequest{Path: map[string]string{"id": document.ID}, Body: map[string]any{"name": "Tour notes, renamed.md"}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/approval-requests", Status: http.StatusCreated,
			Setup: onSpec(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any {
				return map[string]any{"summary": "The tour asks for the spec's approval."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.Document(t)
				tour.DocumentAsk(t, document)
				return TourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/asks", Name: "the open ones, with the thread and the mark", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.Document(t)
				tour.DocumentAsk(t, document)
				return TourRequest{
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				return TourRequest{Path: map[string]string{"id": issue.Document, "block_id": tour.FirstBlock(t, issue.Document)}, As: alice}
			},
			Missing: append([]TourMissing{{Param: "block_id", Value: "no-such-block", Code: apicode.BlockNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/changes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key, name := tour.Issue(t).Key, "Tour changes "+uuid.NewString()[:8]+".md"
				document := tour.IssueDocument(t, key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote first.\n")
				tour.IssueDocument(t, key, name, "# Changes\n\n## Scope\n\nWhat the tour wrote next.\n")
				return TourRequest{
					Path: map[string]string{"id": document.ID}, Query: url.Values{"version_from": {"1"}, "version_to": {"2"}}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.Document(t)
				tour.DocumentComment(t, document)
				return TourRequest{Path: map[string]string{"id": document}, As: alice}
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
			Setup: onSpec(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any {
				return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/plan-reviews", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				plan := tour.IssueDocument(t, tour.Issue(t).Key, "plan.md", "# Plan\n\nThe tour's plan.\n")
				return TourRequest{
					Path: map[string]string{"id": plan.ID}, Body: map[string]any{"version": tour.latestVersion(t, plan.ID)}, As: alice,
				}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/rebuilds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"id": tour.UnloadableDocument(t)}, Body: map[string]any{}, As: alice}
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
			Setup: onSpec(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any {
				return map[string]any{"state": "approved"}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews", Name: "guarded by the version read", Status: http.StatusCreated,
			Setup: onSpec(nil, func(t *testing.T, tour *RouteTour, issue apitest.TourIssue) any {
				return map[string]any{"state": "changes_requested", "reason": "The tour wants more.", "version": tour.latestVersion(t, issue.Document)}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/spec-form", Status: http.StatusOK,
			Setup: onSpec(url.Values{"version": {"1"}}, nil), Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/subscribers", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.Document(t)
				tour.SubscribeToDocument(t, document)
				return TourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/artifacts/{id}/subscribers/{session_id}", Status: http.StatusAccepted,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				document := tour.Document(t)
				return TourRequest{Path: map[string]string{"id": document, "session_id": tour.SubscribeToDocument(t, document)}, As: alice}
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
			Setup: onSpec(nil, func(*testing.T, *RouteTour, apitest.TourIssue) any {
				return map[string]any{"summary": "The version the tour names."}
			}),
			Missing: documentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Status: http.StatusOK,
			Setup:   tourVersion(nil),
			Missing: append([]TourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "its Markdown, downloaded", Status: http.StatusOK,
			Setup:   tourVersion(url.Values{"download": {"true"}}),
			Missing: append([]TourMissing{{Param: "number", Value: "999", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Name: "a file's bytes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				file := tour.issueFile(t, tour.Issue(t).Key)
				return TourRequest{Path: map[string]string{"id": file.ID, "number": "1"}, As: alice}
			},
			Missing: append([]TourMissing{{Param: "number", Value: "2", Code: apicode.VersionNotFound}}, documentMissing...),
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Name: "the spec by its slug, with its text and its blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				return TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"slug": {tour.SlugOf(t, issue.Document)}, "include": {"text,blocks"}},
					As:    alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Issue(t).Key},
					Body: map[string]any{"name": "tour-findings.md", "content": "# Findings\n\nWhat the tour found.\n"}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Name: "a file", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Body: upload("tour-log.txt"), As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				CreateProjectDocument(t, tour.Handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return TourRequest{Path: map[string]string{"key": project}, As: alice}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Name: "its own document by its slug, with its text", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				project := tour.Project(t)
				document := CreateProjectDocument(t, tour.Handler, project, "tour-notes.md", "# Notes\n\nA passage the tour reads.")
				return TourRequest{
					Path:  map[string]string{"key": project},
					Query: url.Values{"issue": {"none"}, "slug": {document.Slug}, "include": {"text"}},
					As:    alice,
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					Body: map[string]any{"name": "tour-design.md", "content": "# Design\n\nThe tour's design.\n"}, As: alice,
				}
			},
			Missing: projectMissing,
		},
	}
}

func tourVersion(query url.Values) func(*testing.T, *RouteTour) TourRequest {
	return func(t *testing.T, tour *RouteTour) TourRequest {
		issue := tour.Issue(t)
		number := strconv.Itoa(tour.latestVersion(t, issue.Document))
		return TourRequest{Path: map[string]string{"id": issue.Document, "number": number}, Query: query, As: TourPerson("alice")}
	}
}

func (tour *RouteTour) IssueDocument(t *testing.T, key, name, content string) model.Artifact {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: %d %s", name, key, created.Code, created.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	AwaitSettled(t, tour.Database, document.ID)
	return document
}

func (tour *RouteTour) issueFile(t *testing.T, key string) model.Artifact {
	t.Helper()
	created := apitest.MultipartRequest(t, tour.Handler, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": "tour-log.txt"},
		"tour-log.txt", "text/plain", []byte("A file the tour keeps.\n"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload a file to %s: %d %s", key, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func (tour *RouteTour) AgentFile(t *testing.T, session string) model.Artifact {
	t.Helper()
	created := apitest.MultipartRequest(t, tour.Handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "tour-report.txt"},
		"tour-report.txt", "text/plain", []byte("A report the tour hands an agent.\n"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload a file to %s: %d %s", session, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func (tour *RouteTour) DocumentAsk(t *testing.T, document string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{
		"question": "Which way does the document go?",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask on %s: %d %s", document, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) DocumentComment(t *testing.T, document string) {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{
		"body": "A comment the tour reads back.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", document, created.Code, created.Body.String())
	}
}

func (tour *RouteTour) latestVersion(t *testing.T, artifact string) int {
	t.Helper()
	var number int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id = $1`, artifact).Scan(&number); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifact, err)
	}
	return number
}

func (tour *RouteTour) SlugOf(t *testing.T, artifact string) string {
	t.Helper()
	var slug string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, artifact).Scan(&slug); err != nil {
		t.Fatalf("read the slug of %s: %v", artifact, err)
	}
	return slug
}

func (tour *RouteTour) FirstBlock(t *testing.T, document string) string {
	t.Helper()
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/artifacts/"+document+"/blocks", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the blocks of %s: %d %s", document, read.Code, read.Body.String())
	}
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, read)
	if len(blocks) == 0 {
		t.Fatalf("the document %s holds no block", document)
	}
	return blocks[0].ID
}

func (tour *RouteTour) SubscribeToDocument(t *testing.T, document string) string {
	t.Helper()
	var project, slug string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key, slug from artifacts where id = $1`, document).Scan(&project, &slug); err != nil {
		t.Fatalf("read the document %s: %v", document, err)
	}
	session := "session-tour-subscriber-" + uuid.NewString()[:8]
	tour.Set(t, sidebyside.State{Interests: &sidebyside.Interests{Session: session, Topics: []string{contracts.DispatchDocumentSubject(project, slug, ">")}}})
	return session
}

func (tour *RouteTour) UnloadableDocument(t *testing.T) string {
	t.Helper()
	document := tour.Document(t)
	AwaitSettled(t, tour.Database, document)
	tour.Set(t, sidebyside.State{Evicted: document})
	apitest.BreakHistory(t, tour.Database, document)
	return document
}
