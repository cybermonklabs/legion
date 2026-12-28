package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func createProjectDocument(t *testing.T, handler http.Handler, project, name, content string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create project document: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact
}

// TestAnItemOfADocumentWithoutKeysNamesItsProject writes on a document that the key fill has not reached. No fill adds
// a project to a graph node, so the write must take it from the document and not from the document's keys.
func TestAnItemOfADocumentWithoutKeysNamesItsProject(t *testing.T) {
	t.Parallel()
	const session = "answers-on-a-document-without-keys"
	handler, database := newTargetedMessageHandler(t, failingSendListener(t, session))
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	path := "/api/v1/artifacts/" + document.ID
	mention := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, path+"/comments", map[string]any{
		"body": "Does this still hold?", "mentions": []map[string]string{{"target": "session:" + session}},
	}, "alice"))
	settledCommentDeliveries(t, database, mention.ID)
	keylesstest.DropConstraints(t, database.Pool)
	for _, item := range []struct {
		name, kind string
		write      func() *httptest.ResponseRecorder
	}{
		{"question", "ask", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, path+"/asks", map[string]any{"question": "Which part comes first?"}, "alice")
		}},
		{"comment", "comment", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, path+"/comments", map[string]any{"body": "The first part holds."}, "alice")
		}},
		{"answer to a mention", "comment", func() *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mention.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "It holds.",
			})
		}},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update artifacts set subject_project = null, owner = null, parties = null where id = $1`, document.ID)
			return err
		}); err != nil {
			t.Fatalf("take the document's keys away: %v", err)
		}
		written := item.write()
		if written.Code != http.StatusCreated {
			t.Fatalf("write the %s: status=%d body=%s", item.name, written.Code, written.Body.String())
		}
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, written).ID
		var project string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from graph_nodes where kind = $1 and id = $2`,
			item.kind, id).Scan(&project); err != nil || project != "CORE" {
			t.Errorf("the node of the %s names the project %q (%v), want CORE", item.name, project, err)
		}
	}
}

func TestCreateProjectDocumentJSONAndMultipart(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create JSON project document: status=%d body=%s", created.Code, created.Body.String())
	}
	first := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, created)
	if first.Artifact.IssueKey != nil || first.Artifact.Project != "CORE" || first.Artifact.Primary || first.Artifact.Slug != "design-notes" || first.Artifact.RefKey != "CORE/design-notes" || first.Version.Number != 1 {
		t.Fatalf("project document = %#v version=%#v", first.Artifact, first.Version)
	}

	image := multipartRequest(t, handler, "/api/v1/projects/CORE/artifacts", map[string]string{"name": "diagram.png"}, "diagram.png", "image/png", pngBytes("diagram"), "alice")
	if image.Code != http.StatusCreated {
		t.Fatalf("create project image: status=%d body=%s", image.Code, image.Body.String())
	}
	imageUpload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, image)
	if imageUpload.Artifact.Kind != "image" || imageUpload.Artifact.IssueKey != nil || imageUpload.Artifact.Project != "CORE" {
		t.Fatalf("project image = %#v", imageUpload.Artifact)
	}

	updated := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Revised notes\n",
		"precondition": uploadBase(t, handler, first.Artifact.ID),
	}, "alice")
	if updated.Code != http.StatusCreated {
		t.Fatalf("update JSON project document: status=%d body=%s", updated.Code, updated.Body.String())
	}
	second := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, updated)
	if second.Artifact.ID != first.Artifact.ID || second.Version.Number != 2 {
		t.Fatalf("project document update = %#v version=%#v, want artifact %q version 2", second.Artifact, second.Version, first.Artifact.ID)
	}
}

// If this test fails because it is brittle, delete it.
func TestListProjectArtifactsIncludesIssueArtifactsExceptPrimaries(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Issue",
	}, "alice"))
	if uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "notes.md", "content": "# Notes\n",
	}, "alice"); uploaded.Code != http.StatusCreated {
		t.Fatalf("upload issue artifact: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	projectDocument := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list project artifacts: status=%d body=%s", listed.Code, listed.Body.String())
	}
	artifacts := decodeBody[[]model.Artifact](t, listed)
	if len(artifacts) != 2 || artifacts[0].Slug != "notes-md" || artifacts[0].IssueKey == nil || *artifacts[0].IssueKey != issue.Key || artifacts[1].ID != projectDocument.ID || artifacts[1].IssueKey != nil {
		t.Fatalf("project artifacts = %#v", artifacts)
	}

	unlinked := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if values := decodeBody[[]model.Artifact](t, unlinked); len(values) != 1 || values[0].ID != projectDocument.ID {
		t.Fatalf("unlinked project artifacts = %#v", values)
	}

	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/artifacts", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("list unknown project artifacts: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectArtifactSlugRoutesMirrorIssueRoutes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	artifact := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	base := "/api/v1/projects/CORE/artifacts/" + artifact.Slug

	details := dispatchRequest(t, handler, http.MethodGet, base, nil, "alice")
	if details.Code != http.StatusOK || !strings.Contains(details.Body.String(), `"slug":"`+artifact.Slug+`"`) {
		t.Fatalf("read project document: status=%d body=%s", details.Code, details.Body.String())
	}
	text := dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Design notes\n"`) {
		t.Fatalf("read project document text: status=%d body=%s", text.Code, text.Body.String())
	}
	version := dispatchRequest(t, handler, http.MethodGet, base+"/versions/1", nil, "alice")
	if version.Code != http.StatusOK || !strings.Contains(version.Body.String(), `"number":1`) {
		t.Fatalf("read project document version: status=%d body=%s", version.Code, version.Body.String())
	}
	named := dispatchRequest(t, handler, http.MethodPost, base+"/versions", map[string]string{"summary": "Initial review"}, "alice")
	if named.Code != http.StatusCreated || !strings.Contains(named.Body.String(), `"named":true`) {
		t.Fatalf("name project document version: status=%d body=%s", named.Code, named.Body.String())
	}
	edited := dispatchRequest(t, handler, http.MethodPost, base+"/edits", map[string]any{
		"ops": []model.EditOp{{Op: "replace", Find: "notes", With: "plan"}},
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("edit project document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text = dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "Design plan") {
		t.Fatalf("read edited project document: status=%d body=%s", text.Code, text.Body.String())
	}
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/artifacts/missing", nil, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
		t.Fatalf("read missing project artifact: status=%d body=%s", missing.Code, missing.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectUploadRejectsUnknownProjectAndPrimary(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	unknown := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/NOPE/artifacts", map[string]string{
		"name": "Design notes", "content": "# Design notes\n",
	}, "alice")
	if unknown.Code != http.StatusNotFound || !strings.Contains(unknown.Body.String(), `"code":"PROJECT_NOT_FOUND"`) {
		t.Fatalf("upload to unknown project: status=%d body=%s", unknown.Code, unknown.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	primary := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/artifacts", map[string]any{
		"name": "Design notes", "content": "# Design notes\n", "primary": true,
	}, "alice")
	if primary.Code != http.StatusBadRequest || !strings.Contains(primary.Body.String(), `"code":"ARTIFACT_INPUT"`) {
		t.Fatalf("upload primary project artifact: status=%d body=%s", primary.Code, primary.Body.String())
	}
}

func TestTheProjectArtifactListKeepsASecondaryDocumentsApproval(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "ACME")
	issue := asOfIssue(t, world.handler, map[string]any{
		"project": "ACME", "title": "List the secondary approval", "spec": "# Spec\n\nReview both documents.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	first := uploadDocument(t, world.handler, owner, "verification.md", "# Verification\n\nOne.\n")
	second := uploadDocument(t, world.handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	request := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, asOfSessionWrite(t, world.handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"include_verification": true})).Ask
	if request.Approval == nil || len(request.Approval.Documents) != 2 ||
		request.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
		request.Approval.Documents[1].ArtifactID != second.Artifact.ID {
		t.Fatalf("approval request = %#v, want the spec then its secondary document", request.Approval)
	}
	projectDocument := createProjectDocument(t, world.handler, "ACME", "Design notes", "# Design notes\n")
	world.settle(t)
	wantApproval := &model.ArtifactApproval{
		State: "awaiting", LatestVersion: second.Version.Number, AskID: &request.ID,
		RequestedBy: &request.Author, WaitingOn: "human", Documents: request.Approval.Documents,
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + second.Artifact.ID,
		"/api/v1/projects/ACME/artifacts",
		"/api/v1/projects/ACME/artifacts?unlinked=false",
	} {
		response := dispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var verification model.Artifact
		if target == "/api/v1/artifacts/"+second.Artifact.ID {
			verification = decodeBody[model.Artifact](t, response)
		} else {
			artifacts := decodeBody[[]model.Artifact](t, response)
			if len(artifacts) != 2 || artifacts[0].ID != second.Artifact.ID || artifacts[1].ID != projectDocument.ID {
				t.Fatalf("GET %s: artifacts = %#v, want the secondary then the unlinked document without the primary", target, artifacts)
			}
			verification = artifacts[0]
		}
		if !reflect.DeepEqual(verification.Approval, wantApproval) {
			t.Errorf("GET %s: approval = %#v, want %#v", target, verification.Approval, wantApproval)
		}
		if len(verification.Versions) != 2 || verification.Versions[0].Number != first.Version.Number ||
			verification.Versions[1].Number != second.Version.Number {
			t.Errorf("GET %s: versions = %#v, want both versions in order", target, verification.Versions)
		}
	}
	unlinked := dispatchRequest(t, world.handler, http.MethodGet, "/api/v1/projects/ACME/artifacts?unlinked=true", nil, "alice")
	if unlinked.Code != http.StatusOK {
		t.Fatalf("list unlinked project artifacts: status=%d body=%s", unlinked.Code, unlinked.Body.String())
	}
	if artifacts := decodeBody[[]model.Artifact](t, unlinked); len(artifacts) != 1 || artifacts[0].ID != projectDocument.ID ||
		artifacts[0].Approval == nil || artifacts[0].Approval.State != "draft" || len(artifacts[0].Versions) != 1 {
		t.Fatalf("unlinked artifacts = %#v, want only the draft project document with its version", artifacts)
	}
}
