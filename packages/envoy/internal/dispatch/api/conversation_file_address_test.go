package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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

// The mounted writer creates the file and both versions; only the trusted parent row is
// given explicit party evidence. The late tie and the explicit-party copy are separate
// controls: restoring the tie re-key changes the old rows, and dropping the parent's
// parties in the version trigger changes the second upload's version.
func TestAnUploadedConversationFileAndItsCopiesDoNotFollowALaterPersonTie(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	const session = "01a1058e-f14f-7684-87eb-3dc885955554"
	const owner = "alice"
	const name = "notes.png"
	const party = "session:" + session
	const unplaced = "<null> " + party + " {" + party + "}"
	const explicit = "<null> " + party + " {" + party + ",person:carol}"
	const placed = "HIDDEN <null> {person:carol}"
	base := "/api/v1/agents/" + session + "/artifacts"
	address := "agent/" + session + "/notes-png"

	seedMember(t, database, deps, owner, "full", "")
	seedMember(t, database, deps, sightOutsider, "full", "")
	seedExec(t, database, "seed the private project's row", `insert into projects (key, name, default_assignee) values ('HIDDEN', 'Hidden', 'alice')`)
	seedExec(t, database, "seed an unplaced session", `insert into agent_sessions (id) values ($1)`, session)
	// The key-only slice does not change these routes' existing sightUntilPrivate
	// behavior. Slice 4 checks denial after the request paths read under the policy.
	seedExec(t, database, "record the project the session acted in", `insert into session_projects (session_id, project_key) values ($1, 'HIDDEN')`, session)
	seedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	seedExec(t, database, "tie the session to its owner before the file exists", `insert into session_owners (session_id, login) values ($1, $2)`, session, owner)
	by := model.Actor{Kind: "user", ID: owner}
	accessWrite(t, database, "make HIDDEN private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "HIDDEN", owner, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HIDDEN", model.ProjectPrivate, by)
		return err
	})

	upload := func(image []byte, number int) model.Artifact {
		t.Helper()
		write := multipartRequest(t, handler, base, map[string]string{"name": name}, name, "image/png", image, owner)
		if write.Code != http.StatusCreated {
			t.Fatalf("upload version %d: status=%d body=%s", number, write.Code, write.Body.String())
		}
		got := decodeBody[artifactUploadResponse](t, write)
		if got.Artifact.ID == "" || got.Artifact.RefKey != address || got.Version.Number != number {
			t.Fatalf("upload version %d returned file %s at %q and version %d, want %s and version %d", number, got.Artifact.ID, got.Artifact.RefKey, got.Version.Number, address, number)
		}
		return got.Artifact
	}
	first := pngBytes("before the tie")
	file := upload(first, 1)
	path := base + "/" + file.Slug
	read := func(phase, version string, image []byte) {
		t.Helper()
		metadata := dispatchRequest(t, handler, http.MethodGet, path, nil, owner)
		if metadata.Code != http.StatusOK {
			t.Fatalf("%s: owner GET file: status=%d body=%s", phase, metadata.Code, metadata.Body.String())
		}
		if got := decodeBody[model.Artifact](t, metadata); got.ID != file.ID || got.RefKey != address || got.Project != "" {
			t.Errorf("%s: owner reads file %s at %q with project %q, want %s at %q with no project", phase, got.ID, got.RefKey, got.Project, file.ID, address)
		}
		versionPath := path + "/versions/" + version
		data := dispatchRequest(t, handler, http.MethodGet, versionPath, nil, owner)
		if data.Code != http.StatusOK || !bytes.Equal(data.Body.Bytes(), image) {
			t.Errorf("%s: owner GET version %s: status=%d bytes=%d, want 200 with the uploaded bytes", phase, version, data.Code, data.Body.Len())
		}
		outsideMeta := dispatchRequest(t, handler, http.MethodGet, path, nil, sightOutsider)
		if outsideMeta.Code != http.StatusOK {
			t.Errorf("%s: full outsider GET file before the policy flip: status=%d, want the existing 200", phase, outsideMeta.Code)
		} else if got := decodeBody[model.Artifact](t, outsideMeta); got.ID != file.ID || got.RefKey != address {
			t.Errorf("%s: full outsider reads file %s at %q, want %s at %q before the policy flip", phase, got.ID, got.RefKey, file.ID, address)
		}
		outsideData := dispatchRequest(t, handler, http.MethodGet, versionPath, nil, sightOutsider)
		if outsideData.Code != http.StatusOK || !bytes.Equal(outsideData.Body.Bytes(), image) {
			t.Errorf("%s: full outsider GET version %s before the policy flip: status=%d bytes=%d, want the existing 200 with the uploaded bytes", phase, version, outsideData.Code, outsideData.Body.Len())
		}
	}
	check := func(phase, firstKey, secondKey, countKey, searchKey, fileKey string) {
		t.Helper()
		for _, row := range []struct{ table, project, where, want string }{
			{"artifacts", "subject_project", "id = $1", fileKey},
			{"artifact_versions", "project_key", "artifact_id = $1 and number = 1", firstKey},
			{"artifact_versions", "project_key", "artifact_id = $1 and number = 2", secondKey},
			{"artifact_version_counts", "project_key", "artifact_id = $1", countKey},
			{"document_search", "project_key", "artifact_id = $1 and number = 1", searchKey},
		} {
			if row.want == "" {
				continue
			}
			var project, keyOwner, parties string
			if err := database.Pool.QueryRow(ctx, `select coalesce(`+row.project+`, '<null>'),
				coalesce(owner, '<null>'), coalesce(parties::text, '<null>')
				from `+row.table+` where `+row.where, file.ID).Scan(&project, &keyOwner, &parties); err != nil {
				t.Fatalf("%s: read %s (%s): %v", phase, row.table, row.where, err)
			}
			if got := project + " " + keyOwner + " " + parties; got != row.want {
				t.Errorf("%s: %s (%s) keys = %s, want %s", phase, row.table, row.where, got, row.want)
			}
		}
	}

	// Images do not go through the document-text indexer. Supply its row as an independent
	// child-trigger fixture, without supplying its key. The upload already wrote the count.
	seedExec(t, database, "write a search copy for the uploaded file", `insert into document_search (artifact_id, number, created_at, search)
		values ($1, 1, now(), to_tsvector('simple', 'notes'))`, file.ID)
	check("before the late tie", unplaced, "", unplaced, unplaced, unplaced)
	read("before the late tie", "1", first)
	seedExec(t, database, "tie the already-written session to the full outsider", `insert into session_owners (session_id, login) values ($1, $2)`, session, sightOutsider)
	check("after the late tie", unplaced, "", unplaced, unplaced, unplaced)
	read("after the late tie", "1", first)

	// The upload has no explicit-party input. Add only the trusted parent's evidence, then
	// write the next version through the same upload. Do not stamp any of the copies by hand.
	seedExec(t, database, "record explicit file evidence", `update artifacts set parties = array_append(parties, 'person:carol') where id = $1`, file.ID)
	second := pngBytes("after the late tie")
	if got := upload(second, 2); got.ID != file.ID {
		t.Fatalf("the second upload wrote a different file %s, want %s", got.ID, file.ID)
	}
	check("after the explicit-party upload", unplaced, explicit, unplaced, unplaced, explicit)
	for _, table := range []string{"artifact_versions", "artifact_version_counts", "document_search"} {
		seedExec(t, database, "leave "+table+" for the fill", `update `+table+` set project_key = null, owner = null, parties = null where artifact_id = $1`, file.ID)
	}
	seedExec(t, database, "leave the parent for the fill without removing its evidence", `update artifacts set owner = null where id = $1`, file.ID)
	if err := store.FillKeys(ctx, database, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("fill the uploaded file and its copies: %v", err)
	}
	check("after filling", explicit, explicit, explicit, explicit, explicit)

	seedExec(t, database, "place the session in HIDDEN", `update agent_sessions set project_key = 'HIDDEN' where id = $1`, session)
	check("after placement", placed, placed, placed, placed, placed)
	read("after placement", "1", first)
	read("after placement", "2", second)
}
