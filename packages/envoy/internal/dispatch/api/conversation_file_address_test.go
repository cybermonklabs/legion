package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A conversation file of a session placed in a project, written as the release before the key
// migrations writes it (its keys written null as the owner, no trigger firing) and keyed by the key
// fill, keeps its address agent/<session>/<slug> and a null project_key, and takes the session's
// project as its subject_project alone: GET /api/v1/projects/{key}/artifacts of that project lists
// the project's own document and not the file.
//
// Control: listProjectArtifacts reading subject_project in place of project_key fails it on the
// list, which then names the file. A fill that wrote the session's project into project_key in
// place of subject_project would move the file's address to <PROJECT>/<slug> and list it, but
// artifacts_one_owner refuses that write for a conversation file, so such a fill fails it at the
// fill.
func TestAConversationFileKeepsItsAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	ctx := context.Background()
	const session = "01a1058e-f14f-7684-87eb-3dc885955554"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ADDR', 'Address', 'alice')`,
		`insert into agent_sessions (id, project_key) values ('` + session + `', 'ADDR')`,
		`insert into artifacts (project_key, slug, name, kind, created_by)
			values ('ADDR', 'plan-md', 'plan.md', 'doc', '{"kind":"user","id":"alice"}')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the project, the session and the documents: %v\n%s", err, statement)
		}
	}
	uploaded := multipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts",
		map[string]string{"name": "notes.png"}, "notes.png", "image/png", pngBytes("conversation notes"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the conversation file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unkeying: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`update artifacts set subject_project = null, owner = null, parties = null`,
		`update artifact_versions set project_key = null, owner = null, parties = null`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("leave the documents as the release before stored them: %v\n%s", err, statement)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unkeying: %v", err)
	}

	if err := store.FillKeys(ctx, database, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("the key fill: %v", err)
	}
	var refKey string
	var projectKey, subjectProject *string
	if err := database.Pool.QueryRow(ctx, `select ref_key, project_key, subject_project from artifacts where session_id = $1`, session).
		Scan(&refKey, &projectKey, &subjectProject); err != nil {
		t.Fatalf("read the conversation file: %v", err)
	}
	if want := "agent/" + session + "/notes-png"; refKey != want || projectKey != nil {
		t.Errorf("the conversation file after the fill is at %s with project_key %q, want %s with none", refKey, deref(projectKey), want)
	}
	if subjectProject == nil || *subjectProject != "ADDR" {
		t.Errorf("the conversation file after the fill holds subject_project %q, want ADDR, its session's project", deref(subjectProject))
	}
	var versionProject *string
	if err := database.Pool.QueryRow(ctx, `select v.project_key from artifact_versions v
		join artifacts a on a.id = v.artifact_id where a.session_id = $1 and v.number = 1`, session).
		Scan(&versionProject); err != nil || versionProject == nil || *versionProject != "ADDR" {
		t.Fatalf("the uploaded version after the fill holds project_key %q, want ADDR: %v", deref(versionProject), err)
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/ADDR/artifacts", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list ADDR's documents: status=%d body=%s", response.Code, response.Body.String())
	}
	var slugs []string
	for _, artifact := range decodeBody[[]model.Artifact](t, response) {
		slugs = append(slugs, artifact.Slug)
		if artifact.SessionID != nil {
			t.Errorf("ADDR's document list names the conversation file %s of session %s", artifact.RefKey, *artifact.SessionID)
		}
	}
	if len(slugs) != 1 || slugs[0] != "plan-md" {
		t.Errorf("ADDR's document list holds %v, want its own document plan-md alone", slugs)
	}
}
