package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func documentDeleteOn(t testing.TB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "document-delete")
	if err := os.WriteFile(path, []byte("on\n"), 0o600); err != nil {
		t.Fatalf("enable document delete: %v", err)
	}
	return path
}

func restoredDocument(t *testing.T, handler http.Handler, artifactID string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/restores", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("restore document %s: status=%d body=%s, want 200", artifactID, response.Code, response.Body.String())
	}
	document := decodeBody[model.Artifact](t, response)
	if document.ID != artifactID || document.DeletedAt != nil || document.DeletedBy != nil {
		t.Fatalf("restore document %s answered %s, want the document live", artifactID, response.Body.String())
	}
	return document
}

func issueIn(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": "The spec of " + title + ".\n", "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response).Key
}

func removeDocument(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID, nil, "alice")
}

func removedDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	response := removeDocument(t, handler, artifactID)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("remove document %s: status=%d body=%s, want 204 and no body", artifactID, response.Code, response.Body.String())
	}
}

func markDeleted(t *testing.T, database *store.Store, artifactID string, deleteCount int) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.removed", `mark as (
		insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
		select id, now(), '{"kind":"user","id":"alice"}', $2 from doc
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by,
			delete_count = greatest(d.delete_count + 1, excluded.delete_count)
		returning artifact_id)`, deleteCount)
}

func unmarkDeleted(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	markHistory(t, database, artifactID, "artifact.restored", `mark as (
		update artifact_deletions d set deleted_at = null, deleted_by = null from doc
		where d.artifact_id = doc.id and $2::int is not null
		returning d.artifact_id)`, 0)
}

func markHistory(t *testing.T, database *store.Store, artifactID, eventType, mark string, count int) {
	t.Helper()
	var marked string
	var events int
	if err := database.Pool.QueryRow(context.Background(), `
		with doc as (
			select id, issue_key, kind, name, slug, is_primary, project_key, ref_key, created_at, created_by, session_id
			from artifacts where id = $1::uuid),
		issue_seq as (update issues i set last_seq = i.last_seq + 1 from doc where i.key = doc.issue_key
			returning i.last_seq),
		doc_seq as (update artifacts a set last_seq = a.last_seq + 1 from doc where a.id = doc.id and doc.issue_key is null
			returning a.last_seq),
		`+mark+`,
		event as (insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
			select doc.issue_key, case when doc.issue_key is null then doc.id end,
				coalesce((select last_seq from issue_seq), (select last_seq from doc_seq)), $3,
				'{"kind":"user","id":"alice"}',
				jsonb_build_object('artifact', jsonb_build_object('id', doc.id, 'kind', doc.kind, 'name', doc.name,
					'slug', doc.slug, 'primary', doc.is_primary, 'project', doc.project_key, 'ref_key', doc.ref_key,
					'versions', null, 'issue_key', doc.issue_key, 'created_at', doc.created_at,
					'created_by', doc.created_by, 'session_id', doc.session_id)),
				false, now()
			from doc returning id)
		select coalesce((select artifact_id::text from mark), ''), (select count(*)::int from event)
	`, artifactID, count, eventType).Scan(&marked, &events); err != nil {
		t.Fatalf("write the %s of the document %s as a build of the marked delete wrote it: %v", eventType, artifactID, err)
	}
	if marked != artifactID || events != 1 {
		t.Fatalf("the %s of the document %s wrote the row of %q and %d events, want its own row and one event", eventType, artifactID, marked, events)
	}
}

func emptyDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts",
		map[string]any{"name": name}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("make %q with no content: status=%d body=%s", name, response.Code, response.Body.String())
	}
	made := decodeBody[uploadedArtifact](t, response)
	if made.Artifact.Kind != "doc" || len(made.Artifact.Versions) != 1 {
		t.Fatalf("%q made = %#v, want one empty document of kind doc", name, made.Artifact)
	}
	return made.Artifact
}

func deletedMark(t *testing.T, database *store.Store, artifactID string) (*time.Time, *model.Actor) {
	t.Helper()
	var at *time.Time
	var by []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select d.deleted_at, d.deleted_by from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1`, artifactID).Scan(&at, &by); err != nil {
		t.Fatalf("read the mark of %s: %v", artifactID, err)
	}
	deletedAt, deletedBy, err := model.DeletedPostMark(at, by)
	if err != nil {
		t.Fatalf("decode the mark of %s: %v", artifactID, err)
	}
	return deletedAt, deletedBy
}

func requireDeletedBy(t *testing.T, database *store.Store, artifactID, kind, id string) {
	t.Helper()
	at, by := deletedMark(t, database, artifactID)
	if at == nil || by == nil || by.Kind != kind || by.ID != id {
		t.Fatalf("the mark of %s is at %v by %+v, want it deleted by %s %s", artifactID, at, by, kind, id)
	}
}

func documentAppendCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var appends int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&appends); err != nil {
		t.Fatalf("count the document's stored appends: %v", err)
	}
	return appends
}

// TestTheTextReadsAnswerTheDocumentsCountOfDeletes: each text route answers delete_count beside
// the markdown: 0 for a document never deleted - the member is there, not omitted - and, for a
// document a database holds marked by a build of the marked delete, the count its row of
// artifact_deletions holds, which is how many times that build deleted it. No route of this build
// raises it, so a page of this build keeps every edit it saved (pending-edits' count rule).
func TestTheTextReadsAnswerTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	live := uploadDocument(t, handler, owner, "design.md", "# Design\n\nWritten in.\n").Artifact
	untouched := emptyDocument(t, handler, issue, "Scratch notes")
	requireCount := func(document model.Artifact, want string) {
		t.Helper()
		for _, route := range []string{
			"/api/v1/artifacts/" + document.ID + "/text",
			owner + "/artifacts/" + document.Slug + "/text",
		} {
			response := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", route, response.Code, response.Body.String())
			}
			answer := decodeBody[map[string]json.RawMessage](t, response)
			if got := string(answer["delete_count"]); got != want {
				t.Fatalf("%s answered delete_count %q, want %s: %s", route, got, want, response.Body.String())
			}
		}
	}

	requireCount(live, "0")
	if response := removeDocument(t, handler, live.ID); response.Code != http.StatusConflict {
		t.Fatalf("remove the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+live.ID+"/restores", nil, "alice"); response.Code != http.StatusConflict {
		t.Fatalf("restore the written document: status=%d body=%s, want 409", response.Code, response.Body.String())
	}
	requireCount(live, "0")
	requireCount(untouched, "0")

	markDeleted(t, database, live.ID, 2)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, live.ID); err != nil {
		t.Fatalf("clear the mark as a restore of that build cleared it: %v", err)
	}
	requireCount(live, "2")
}

// A browser can cache a 410 indefinitely unless the server prohibits it.
func TestADeletedDocumentsRefusalNamesWhoAndWhen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 14, 23, 32, 0, time.UTC)
	document := model.Artifact{ID: "0193b4c2-7d1e-7a00-8000-000000000001", Slug: "design-md", Name: "design.md", Kind: "doc", Project: "NAME"}
	if refusal := artifactDeletedError(document); refusal != nil {
		t.Fatalf("the refusal of a live document = %v, want none", refusal)
	}
	document.DeletedAt, document.DeletedBy = &at, &model.Actor{Kind: "session", ID: "ses-other"}
	response := httptest.NewRecorder()
	(&server{}).writeHandlerError(response, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+document.ID, nil),
		artifactDeletedError(document))
	body := decodeBody[struct {
		Code      string      `json:"code"`
		DeletedAt time.Time   `json:"deleted_at"`
		DeletedBy model.Actor `json:"deleted_by"`
		Error     string      `json:"error"`
	}](t, response)
	if response.Code != http.StatusGone || body.Code != apicode.ArtifactDeleted.V1Name() || !body.DeletedAt.Equal(at) ||
		body.DeletedBy.Kind != "session" || body.DeletedBy.ID != "ses-other" {
		t.Fatalf("the refusal answered %d %s, want 410 ARTIFACT_DELETED with the mark", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("the refusal's Cache-Control = %q, want no-store", got)
	}
	for _, mark := range []string{document.Name, "ses-other", at.Format(time.RFC3339)} {
		if !strings.Contains(body.Error, mark) {
			t.Errorf("the refusal's message %q does not name %q", body.Error, mark)
		}
	}
	checkDocumentFlagInRefusal(t, "read a marked document with restore disabled", body.Error, "NAME")
}

func requireLive(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if at, by := deletedMark(t, database, artifactID); at != nil || by != nil {
		t.Fatalf("the mark of %s is at %v by %+v, want the document live", artifactID, at, by)
	}
}

type documentMarkEvent struct {
	IssueKey   *string
	ArtifactID *string
	Actor      model.Actor
	Payload    json.RawMessage
}

func documentMarkEvents(t *testing.T, database *store.Store, eventType, artifactID string) []documentMarkEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, artifact_id::text, actor, payload from events
		where type = $1 and payload->'artifact'->>'id' = $2 order by id
	`, eventType, artifactID)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, artifactID, err)
	}
	defer rows.Close()
	var events []documentMarkEvent
	for rows.Next() {
		var event documentMarkEvent
		var actor []byte
		if err := rows.Scan(&event.IssueKey, &event.ArtifactID, &actor, &event.Payload); err != nil {
			t.Fatalf("read a %s event of %s: %v", eventType, artifactID, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of a %s event of %s: %v", eventType, artifactID, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", eventType, artifactID, err)
	}
	return events
}

func TestTheDeleteTakesEveryWriterOfTheProject(t *testing.T) {
	t.Parallel()
	flag := documentDeleteOn(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{documentDeleteFile: flag})
	open := createInteractionIssue(t, rig.handler, brokerTestProject, "Documents every writer deletes", "The spec.\n").Key
	closed := issueIn(t, rig.handler, brokerTestProject, "A closed issue's documents")
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.broker.Says(sessionToken, liveNamedToken(caller.jkt))

	writers := []struct {
		name, kind, id string
		send           func(*testing.T, string, string) *httptest.ResponseRecorder
	}{
		{"shared agent token", "session", sessionActor()["id"].(string), func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": sessionActor()})
		}},
		{"broker token", "session", brokerTestSession, func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, sessionToken, nil))
		}},
		{"person", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, nil, "alice")
		}},
	}
	closedDocuments := make([]string, len(writers))
	for i := range closedDocuments {
		closedDocuments[i] = uploadDocument(t, rig.handler, "/api/v1/issues/"+closed, fmt.Sprintf("closed-%d.md", i), "# Closed\n\nWritten in.\n").Artifact.ID
	}
	closeIssue(t, rig.handler, closed)

	for i, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			suffix := strconv.Itoa(i)
			writtenOpen := uploadDocument(t, rig.handler, "/api/v1/issues/"+open, "open-"+suffix+".md", "# Open\n\nWritten in.\n").Artifact
			writtenProject := createProjectDocument(t, rig.handler, brokerTestProject, "written-"+suffix+".md", "# Written\n\nWritten in.\n")
			empty := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+brokerTestProject+"/artifacts",
				map[string]any{"name": "Untouched " + suffix}, "alice")
			if empty.Code != http.StatusCreated {
				t.Fatalf("create empty project document: status=%d body=%s", empty.Code, empty.Body.String())
			}
			emptyProject := decodeBody[uploadedArtifact](t, empty).Artifact
			for _, row := range []struct{ id, version string }{
				{writtenOpen.ID, "v1"}, {closedDocuments[i], "v2"}, {writtenProject.ID, "v1"}, {emptyProject.ID, "v2"},
			} {
				response := writer.send(t, http.MethodDelete, "/api/"+row.version+"/artifacts/"+row.id)
				if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
					t.Fatalf("delete %s at %s: status=%d body=%s, want 204 and no body", row.id, row.version, response.Code, response.Body.String())
				}
				requireDeletedBy(t, rig.database, row.id, writer.kind, writer.id)
			}
		})
	}

	readOnly := newBrokerCaller(t)
	const readOnlyName = "a-read-only-token"
	rig.broker.Says(readOnlyName, readOnlyToken(readOnly.jkt))
	readOnlyDoc := uploadDocument(t, rig.handler, "/api/v1/issues/"+open, "read-only.md", "# Kept\n\nWritten in.\n").Artifact
	private := createInteractionIssue(t, rig.handler, "PRV", "A private project's issue", "The spec.\n").Key
	privateDoc := uploadDocument(t, rig.handler, "/api/v1/issues/"+private, "private.md", "# Private\n\nWritten in.\n").Artifact
	seedExec(t, rig.database, "the other project made private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRV'`)
	for _, row := range []struct {
		caller          *brokerCaller
		token, id, code string
	}{
		{readOnly, readOnlyName, readOnlyDoc.ID, "READ_ONLY_TOKEN"},
		{caller, sessionToken, privateDoc.ID, "PROJECT_SCOPE"},
	} {
		for _, version := range []string{"v1", "v2"} {
			base := "/api/" + version + "/artifacts/" + row.id
			for _, write := range []struct{ method, path string }{{http.MethodDelete, base}, {http.MethodPost, base + "/restores"}} {
				response := rig.serve(row.caller.presenting(t, write.method, write.path, row.token, nil))
				expectRefusal(t, write.method+" "+write.path, response, http.StatusForbidden, row.code)
				requireLive(t, rig.database, row.id)
			}
		}
	}
	unselected := createInteractionIssue(t, rig.handler, "UNSEL", "A visible project excluded by the flag", "The spec.\n").Key
	visibleDoc := uploadDocument(t, rig.handler, "/api/v1/issues/"+unselected, "visible.md", "# Visible\n\nWritten in.\n").Artifact
	if err := os.WriteFile(flag, []byte("project:"+brokerTestProject+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, document := range []model.Artifact{visibleDoc, privateDoc} {
			outside := "/api/" + version + "/artifacts/" + document.ID
			response := rig.serve(caller.presenting(t, http.MethodDelete, outside, sessionToken, nil))
			expectRefusal(t, "delete outside the selected project", response, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
			requireLive(t, rig.database, document.ID)
		}

		document := uploadDocument(t, rig.handler, "/api/v1/issues/"+open, version+"-selected.md", "# Selected\n\nWritten in.\n").Artifact
		inside := "/api/" + version + "/artifacts/" + document.ID[:24]
		response := rig.serve(caller.presenting(t, http.MethodDelete, inside, sessionToken, nil))
		if response.Code != http.StatusNoContent {
			t.Fatalf("delete a written document by prefix in the selected project: status=%d body=%s, want 204", response.Code, response.Body.String())
		}
		requireDeletedBy(t, rig.database, document.ID, "session", brokerTestSession)
	}
	if err := os.WriteFile(flag, []byte("project:PRV\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const missingID = "a8016f9d-9177-48bd-8746-39913e73c001"
	if rows := countRows(t, rig.database, `select count(*) from artifacts where id = $1`, missingID); rows != 0 {
		t.Fatal("NORESULT: the missing-document control names a stored artifact")
	}
	for _, version := range []string{"v1", "v2"} {
		send := func(id string) *httptest.ResponseRecorder {
			path := "/api/" + version + "/artifacts/" + id
			return rig.serve(caller.presenting(t, http.MethodDelete, path, sessionToken, nil))
		}
		missing := send(missingID)
		expectRefusal(t, "a missing document", missing, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
		for _, id := range []string{privateDoc.ID, privateDoc.ID[:24]} {
			hidden := send(id)
			if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
				t.Fatalf("hidden %s document %s answered %d %s, missing answered %d %s",
					version, id, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	requireLive(t, rig.database, privateDoc.ID)
}

func TestMarkedDeleteListsTheMissingActorRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "DACT", "A shared token omits its actor", "The spec.\n")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "design.md", "# Design\n\nWritten in.\n").Artifact
	const route = "/api/v2/artifacts/{id}"
	response := agentRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, map[string]any{}, "agent-token")
	expectRefusal(t, "delete by a shared token with no actor", response, http.StatusBadRequest, "ACTOR_KIND")
	requireLive(t, database, document.ID)

	code, _ := refusalOf(t, response)
	_, published := readOpenAPI(t, apiV2)
	if status := published.Paths[route]["delete"].RefusalCodes[code]; status != float64(response.Code) {
		t.Fatalf("%s answered %d %s, but OpenAPI lists %v", route, response.Code, code, status)
	}
}

func TestTheDeleteAndTheRestoreRecordTheirActor(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Who deletes a document", "The spec.\n").Key
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.broker.Says(sessionToken, liveNamedToken(caller.jkt))
	other := map[string]any{"kind": "session", "id": "ses-other"}

	for i, writer := range []struct {
		name, kind, id string
		send           func(*testing.T, string, string) *httptest.ResponseRecorder
	}{
		{"broker token without a body", "session", brokerTestSession, func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, sessionToken, nil))
		}},
		{"shared agent token naming another session", "session", "ses-other", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": other})
		}},
		{"person without a body", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, nil, "alice")
		}},
		{"person naming an actor", "user", "alice", func(t *testing.T, method, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, method, path, map[string]any{"actor": other}, "alice")
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, fmt.Sprintf("notes-%d.md", i), "# Notes\n\nWritten in.\n").Artifact
			path := "/api/v1/artifacts/" + document.ID
			if deleted := writer.send(t, http.MethodDelete, path); deleted.Code != http.StatusNoContent {
				t.Fatalf("delete: status=%d body=%s, want 204", deleted.Code, deleted.Body.String())
			}
			requireDeletedBy(t, rig.database, document.ID, writer.kind, writer.id)
			restored := writer.send(t, http.MethodPost, path+"/restores")
			if answer := decodeBody[model.Artifact](t, restored); restored.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil || answer.DeletedBy != nil {
				t.Fatalf("restore: status=%d body=%s, want 200 with the document live", restored.Code, restored.Body.String())
			}
			requireLive(t, rig.database, document.ID)
			for _, eventType := range []string{"artifact.removed", "artifact.restored"} {
				events := documentMarkEvents(t, rig.database, eventType, document.ID)
				if len(events) != 1 || events[0].Actor.Kind != writer.kind || events[0].Actor.ID != writer.id ||
					events[0].IssueKey == nil || *events[0].IssueKey != issue || events[0].ArtifactID != nil {
					t.Fatalf("%s events of %s: %+v, want one on %s by %s %s", eventType, document.ID, events, issue, writer.kind, writer.id)
				}
			}
		})
	}
}

func documentRowCounts(t *testing.T, database *store.Store, artifactID, refKey string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, read := range []struct{ what, query, arg string }{
		{"versions", `select count(*) from artifact_versions where artifact_id = $1::uuid`, artifactID},
		{"stored updates", `select count(*) from doc_updates where artifact_id = $1::uuid`, artifactID},
		{"comments", `select count(*) from comments where artifact_id::text = $1 or anchor->>'artifact_id' = $1`, artifactID},
		{"asks", `select count(*) from asks where artifact_id::text = $1 or block_artifact_id::text = $1`, artifactID},
		{"reviews", `select count(*) from artifact_reviews where artifact_id = $1::uuid`, artifactID},
		{"check results", `select count(*) from check_results where check_artifact_id = $1::uuid`, artifactID},
		{"read marks", `select count(*) from user_document_reads where artifact_id = $1::uuid`, artifactID},
		{"links to it", `select count(*) from block_refs where to_kind = 'artifact' and to_id = $1`, refKey},
		{"links from it", `select count(*) from block_refs where artifact_id = $1::uuid`, artifactID},
	} {
		var count int
		if err := database.Pool.QueryRow(t.Context(), read.query, read.arg).Scan(&count); err != nil {
			t.Fatalf("count the %s of %s: %v", read.what, artifactID, err)
		}
		counts[read.what] = count
	}
	return counts
}

func TestTheDeleteKeepsTheRowsAndMarksThem(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t), settle: time.Hour})
	issue := createInteractionIssue(t, handler, "KEEP", "A document whose rows stay", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe first version. See dispatch://"+issue+".\n")
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe second version. See dispatch://"+issue+".\n").Artifact
	seedExec(t, database, "a comment anchored in the document", `
		insert into comments (issue_key, author, body, anchor)
		values ($1, '{"kind":"user","id":"alice"}', 'A remark on the design.', jsonb_build_object('artifact_id', $2::text))
	`, issue, document.ID)
	seedExec(t, database, "a resolved ask without an opened event", `
		insert into asks (issue_key, author, question, block_artifact_id, block_id, state, resolution)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1', 'resolved',
			'{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-11-30T00:00:00Z"}')
	`, issue, document.ID)
	seedExec(t, database, "a review of the document", `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, 2, 'approved', '{"kind":"user","id":"alice"}')
	`, document.ID)
	seedExec(t, database, "a check result naming the document", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		                           check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'c-delete', 2, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
		        '{"kind":"user","id":"alice"}')
	`, issue, document.ID)
	if marked := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/documents/"+document.ID+"/read",
		map[string]any{"version": 2}, "alice"); marked.Code != http.StatusOK && marked.Code != http.StatusNoContent {
		t.Fatalf("mark the document read: status=%d body=%s", marked.Code, marked.Body.String())
	}
	uploadDocument(t, handler, owner, "links.md", "# Links\n\nThe design is at dispatch://"+issue+"/artifact/"+document.Slug+".\n")
	if edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Stored before the delete."}},
	}, "alice"); edit.Code != http.StatusOK {
		t.Fatalf("edit design.md: status=%d body=%s", edit.Code, edit.Body.String())
	}
	before := documentRowCounts(t, database, document.ID, document.RefKey)
	for what, count := range before {
		if count == 0 {
			t.Fatalf("the document holds no %s before its delete: %v", what, before)
		}
	}

	removedDocument(t, handler, document.ID)

	if after := documentRowCounts(t, database, document.ID, document.RefKey); !maps.Equal(before, after) {
		t.Fatalf("the delete changed what the tables hold of the document: before %v, after %v", before, after)
	}
	at, by := deletedMark(t, database, document.ID)
	if at == nil || by == nil || by.Kind != "user" || by.ID != "alice" || time.Since(*at) > time.Hour {
		t.Fatalf("the document's row is marked at %v by %+v, want it marked now by alice", at, by)
	}
	removals := documentMarkEvents(t, database, "artifact.removed", document.ID)
	if len(removals) != 1 || removals[0].IssueKey == nil || *removals[0].IssueKey != issue || removals[0].ArtifactID != nil {
		t.Fatalf("the artifact.removed events of the document are %+v, want one on the issue's history", removals)
	}
	var payload struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}
	if err := json.Unmarshal(removals[0].Payload, &payload); err != nil {
		t.Fatalf("decode the artifact.removed payload %s: %v", removals[0].Payload, err)
	}
	if string(payload.Artifact["id"]) != `"`+document.ID+`"` || string(payload.Artifact["slug"]) != `"`+document.Slug+`"` ||
		payload.Artifact["deleted_at"] != nil || payload.Artifact["deleted_by"] != nil {
		t.Fatalf("the artifact.removed payload is %s, want the document as it stood, with no mark", removals[0].Payload)
	}

	project := createProjectDocument(t, handler, "KEEP", "runbook.md", "# Runbook\n\nWritten in.\n")
	removedDocument(t, handler, project.ID)
	requireDeletedBy(t, database, project.ID, "user", "alice")
	owned := documentMarkEvents(t, database, "artifact.removed", project.ID)
	if len(owned) != 1 || owned[0].IssueKey != nil || owned[0].ArtifactID == nil || *owned[0].ArtifactID != project.ID {
		t.Fatalf("the artifact.removed events of the project's document are %+v, want one of the document's own", owned)
	}
}

func TestTheDeleteRefusesThePrimaryAndARoleDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "KEPT", "Documents the issue keeps", "The spec.\n")
	plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nBuild it.\n").Artifact
	for _, id := range []string{issue.PrimaryArtifactID, plan.ID} {
		for _, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+id, nil, "alice")
			expectRefusal(t, "delete protected document "+id, response, http.StatusConflict, "ARTIFACT_NOT_DELETABLE")
		}
		requireLive(t, database, id)
		if events := documentMarkEvents(t, database, "artifact.removed", id); len(events) != 0 {
			t.Fatalf("refused delete of %s appended %+v", id, events)
		}
	}
}

func TestFlagOffKeepsRemovalOfAnUntouchedLegacyRoleDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
	project := "LROLE"
	createReferenceAPIProject(t, handler, project)

	untouched := emptyDocument(t, handler, issueIn(t, handler, project, "Untouched legacy plan"), "Notes.md")
	touched := uploadDocument(t, handler, "/api/v1/issues/"+issueIn(t, handler, project, "Written legacy plan"), "Notes.md", "# Plan\n\nWritten before delete.\n").Artifact
	for _, document := range []model.Artifact{untouched, touched} {
		seedExec(t, database, "a document from before roles", `update artifacts set role = null, slug = 'plan-md', name = 'plan.md' where id = $1`, document.ID)
	}

	path := "/api/v2/artifacts/" + untouched.ID
	removed := dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
	if removed.Code != http.StatusNoContent {
		t.Errorf("remove the untouched legacy plan with the flag off: status=%d body=%s, want 204", removed.Code, removed.Body.String())
	} else {
		expectRefusal(t, "read the permanently removed plan", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
			http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		requireNoDeletionRow(t, database, untouched.ID)
	}

	refused := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+touched.ID, nil, "alice")
	expectRefusal(t, "remove the written legacy plan", refused, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", "plan role")
	_, text := refusalOf(t, refused)
	checkDocumentFlagInRefusal(t, "remove the written legacy plan", text, "")
	requireLive(t, database, touched.ID)
}

func TestTheDeleteRefusesADecisionsDocumentTheStepStillOwes(t *testing.T) {
	t.Parallel()
	flag := documentDeleteOn(t)
	handler, database, deps := newTestServer(t, testServerOptions{documentDeleteFile: flag})
	createReferenceAPIProject(t, handler, "OWED")
	for _, role := range []string{"decisions role", "slug alone"} {
		t.Run(role, func(t *testing.T) {
			issue := issueIn(t, handler, "OWED", "Decided in "+role)
			document := seedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
			if role == "slug alone" {
				seedExec(t, database, "a decisions document from before roles", `update artifacts set role = null where id = $1`, document)
				writeFlagForDocumentTest(t, flag, "off")
				for _, version := range []string{"v1", "v2"} {
					path := "/api/" + version + "/artifacts/" + document
					deleted := dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
					label := "delete decisions document with the flag off at " + path
					expectRefusal(t, label, deleted, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", "decisions step")
					_, text := refusalOf(t, deleted)
					checkDocumentFlagInRefusal(t, label, text, "")

					restored := dispatchRequest(t, handler, http.MethodPost, path+"/restores", nil, "alice")
					expectRefusal(t, "restore decisions document with the flag off at "+path, restored, http.StatusConflict, "RESTORE_NOT_AVAILABLE")
					_, text = refusalOf(t, restored)
					checkDocumentFlagInRefusal(t, "restore decisions document at "+path, text, "OWED")
				}
				writeFlagForDocumentTest(t, flag, "on")
			}
			for _, version := range []string{"v1", "v2"} {
				response := dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+document, nil, "alice")
				expectRefusal(t, "delete decisions document with the flag on at /api/"+version, response, http.StatusConflict, "ARTIFACT_NOT_DELETABLE")
			}
			requireLive(t, database, document)
			if events := documentMarkEvents(t, database, "artifact.removed", document); len(events) != 0 {
				t.Fatalf("refused delete appended %+v", events)
			}
			if role == "slug alone" {
				restoredDocument(t, handler, document)
				requireNoDeletionRow(t, database, document)
				if events := documentMarkEvents(t, database, "artifact.restored", document); len(events) != 0 {
					t.Fatalf("restore of a live decisions document appended %+v", events)
				}
			}
			retireTestDocument(t, database, document)
			removedDocument(t, handler, document)
			requireDeletedBy(t, database, document, "user", "alice")
		})
	}

	t.Run("untouched legacy decisions", func(t *testing.T) {
		issue := issueIn(t, handler, "OWED", "Untouched legacy decisions")
		document := emptyDocument(t, handler, issue, "Notes.md")
		seedExec(t, database, "a decisions document from before roles", `update artifacts set role = null, slug = 'decisions-md', name = 'decisions.md' where id = $1`, document.ID)

		path := "/api/v2/artifacts/" + document.ID
		marked := dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
		expectRefusal(t, "mark the untouched legacy decisions document deleted", marked, http.StatusConflict, "ARTIFACT_NOT_DELETABLE", "decisions step")

		writeFlagForDocumentTest(t, flag, "off")
		removed := dispatchRequest(t, handler, http.MethodDelete, path, nil, "alice")
		if removed.Code != http.StatusNoContent {
			t.Fatalf("remove the untouched legacy decisions document with the flag off: status=%d body=%s, want 204", removed.Code, removed.Body.String())
		}
		expectRefusal(t, "read the permanently removed decisions document", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
			http.StatusNotFound, "ARTIFACT_NOT_FOUND")
		requireNoDeletionRow(t, database, document.ID)
	})
}

func TestTheDeleteRefusesAFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t), files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "FILE", "Files the delete refuses", "The spec.\n").Key
	image := uploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	for _, id := range []string{
		image.ID,
		uploadDeleteTestFile(t, handler, "/api/v1/issues/"+issue+"/artifacts"),
		uploadDeleteTestFile(t, handler, "/api/v1/agents/session-delete-files/artifacts"),
	} {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/artifacts/" + id
			for _, row := range []struct{ method, path string }{{http.MethodDelete, path}, {http.MethodPost, path + "/restores"}} {
				response := dispatchRequest(t, handler, row.method, row.path, nil, "alice")
				expectRefusal(t, row.method+" "+row.path, response, http.StatusBadRequest, "ARTIFACT_KIND_MISMATCH")
			}
		}
		requireLive(t, database, id)
	}
}

func uploadDeleteTestFile(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	response := multipartRequest(t, handler, path, map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("Some data.\n"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload a file at %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return decodeBody[uploadedArtifact](t, response).Artifact.ID
}

func TestASecondDeleteAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "TWICE", "A document deleted twice", "The spec.\n").Key
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	removedDocument(t, handler, document.ID)
	requireDeletedBy(t, database, document.ID, "user", "alice")
	firstAt, firstBy := deletedMark(t, database, document.ID)
	for _, version := range []string{"v1", "v2"} {
		again := sessionRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+document.ID, map[string]any{"actor": sessionActor()})
		if again.Code != http.StatusNoContent || again.Body.Len() != 0 {
			t.Fatalf("second delete at /api/%s: status=%d body=%s, want 204 and no body", version, again.Code, again.Body.String())
		}
	}
	at, by := deletedMark(t, database, document.ID)
	if at == nil || !at.Equal(*firstAt) || by == nil || by.Kind != firstBy.Kind || by.ID != firstBy.ID {
		t.Fatalf("second deletes changed the mark to %v by %+v, want %v by %+v", at, by, firstAt, firstBy)
	}
	if removals := documentMarkEvents(t, database, "artifact.removed", document.ID); len(removals) != 1 {
		t.Fatalf("second deletes left %+v, want only the first artifact.removed", removals)
	}
	if count := countRows(t, database, `select delete_count from artifact_deletions where artifact_id = $1`, document.ID); count != 1 {
		t.Fatalf("second deletes left delete_count %d, want 1", count)
	}
}

func TestARestoreOfALiveDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "BACK", "A document restored", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe first version.\n")
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe second version.\n").Artifact
	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+document.ID+"/restores", nil, "alice")
		answer := decodeBody[model.Artifact](t, response)
		if response.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil || len(answer.Versions) != 2 {
			t.Fatalf("restore live document at /api/%s: status=%d body=%s, want 200 with the document and its two versions", version, response.Code, response.Body.String())
		}
	}
	requireNoDeletionRow(t, database, document.ID)
	if restorations := documentMarkEvents(t, database, "artifact.restored", document.ID); len(restorations) != 0 {
		t.Fatalf("a restore of a live document appended %+v, want nothing", restorations)
	}

	removedDocument(t, handler, document.ID)
	if restored := restoredDocument(t, handler, document.ID); len(restored.Versions) != 2 {
		t.Fatalf("the restore answered %d versions, want the document's two", len(restored.Versions))
	}
	restoredDocument(t, handler, document.ID)
	requireLive(t, database, document.ID)
	restorations := documentMarkEvents(t, database, "artifact.restored", document.ID)
	if len(restorations) != 1 {
		t.Fatalf("the document holds %d artifact.restored events, want one: %+v", len(restorations), restorations)
	}
	var payload struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}
	if err := json.Unmarshal(restorations[0].Payload, &payload); err != nil {
		t.Fatalf("decode the artifact.restored payload %s: %v", restorations[0].Payload, err)
	}
	_, hasApproval := payload.Artifact["approval"]
	if string(payload.Artifact["id"]) != `"`+document.ID+`"` || string(payload.Artifact["versions"]) != "null" || hasApproval ||
		payload.Artifact["deleted_at"] != nil || payload.Artifact["deleted_by"] != nil {
		t.Fatalf("the artifact.restored payload is %s, want the document without versions, approval or mark", restorations[0].Payload)
	}
}

func TestTheTextReadsAnswerTheDocumentsCountAfterEachRealRestore(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\nWritten in.\n").Artifact
	for _, count := range []string{"0", "1", "2"} {
		if count != "0" {
			removedDocument(t, handler, document.ID)
			restoredDocument(t, handler, document.ID)
		}
		for _, target := range []string{"/api/v1/artifacts/" + document.ID + "/text", owner + "/artifacts/" + document.Slug + "/text"} {
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			answer := decodeBody[map[string]json.RawMessage](t, response)
			if got := string(answer["delete_count"]); got != count {
				t.Fatalf("%s answered delete_count %q, want %s", target, got, count)
			}
		}
	}
}

func TestAProjectDocumentAskOrCommentCreateRefusesADeleteThatCommitsBeforeTheLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		version, table string
		body           map[string]any
	}{
		{"v1", "asks", map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}}},
		{"v2", "asks", map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}}},
		{"v1", "comments", map[string]any{"body": "A comment that races a delete."}},
		{"v2", "comments", map[string]any{"body": "A comment that races a delete."}},
	} {
		t.Run(row.version+" "+row.table, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t), settle: time.Hour})
			createReferenceAPIProject(t, handler, "DELR")
			document := createProjectDocument(t, handler, "DELR", "notes.md", "# Notes\n\nLive text.\n")
			deleteHandler, deletePID := oneConnectionHandler(t, deps)
			createHandler, createPID := oneConnectionHandler(t, deps)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the owner lock holder: %v", err)
			}
			defer holder.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), holder, store.ArtifactOwner(document.ID)); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}

			// Both requests read a live document. Queue the delete first on the shared lock.
			deleted := serveRequest(t, deleteHandler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
			if answer, early := storetest.WaitForQueuedBehind(t, holder, deletePID, deleted); early {
				t.Fatalf("DELETE answered %d %s before waiting for the owner lock", answer.Code, answer.Body.String())
			}
			created := serveRequest(t, createHandler, http.MethodPost, "/api/"+row.version+"/artifacts/"+document.ID+"/"+row.table, row.body, "alice")
			if answer, early := storetest.WaitForQueuedBehind(t, holder, createPID, created); early {
				t.Fatalf("create answered %d %s before queueing behind DELETE", answer.Code, answer.Body.String())
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			if answer := testwait.Receive(t, "the delete to commit", deleted); answer.Code != http.StatusNoContent {
				t.Fatalf("DELETE answered %d %s, want 204", answer.Code, answer.Body.String())
			}
			expectRefusal(t, "create racing a committed delete", testwait.Receive(t, "the create's answer", created),
				http.StatusGone, "ARTIFACT_DELETED")
			requireDeletedBy(t, database, document.ID, "user", "alice")
			if rows := countRows(t, database, `select count(*) from `+row.table+` where artifact_id = $1`, document.ID); rows != 0 {
				t.Errorf("the refused create inserted %d %s", rows, row.table)
			}
			if events := countRows(t, database, `select count(*) from events where artifact_id = $1 and type in ('ask.opened', 'comment.created')`, document.ID); events != 0 {
				t.Errorf("the refused create appended %d events", events)
			}
		})
	}
}

func TestADeletedDocumentReadNamesTheStoredMarkUntilRestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{documentDeleteFile: documentDeleteOn(t)})
	issue := createInteractionIssue(t, handler, "NAME", "The refusal names the delete", "# Spec\n").Key
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	path := "/api/v1/artifacts/" + document.ID + "/text"
	if live := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); live.Code != http.StatusOK {
		t.Fatalf("read before delete: %d %s, want 200", live.Code, live.Body.String())
	}
	removedDocument(t, handler, document.ID)
	at, actor := deletedMark(t, database, document.ID)
	if at == nil || actor == nil || actor.ID != "alice" || actor.Kind != "user" {
		t.Fatalf("delete mark = %v by %+v, want a mark by user alice", at, actor)
	}
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	expectRefusal(t, "read after delete", response, http.StatusGone, "ARTIFACT_DELETED")
	body := decodeBody[struct {
		At time.Time   `json:"deleted_at"`
		By model.Actor `json:"deleted_by"`
	}](t, response)
	if !body.At.Equal(*at) || body.By.Kind != "user" || body.By.ID != "alice" {
		t.Fatalf("the refusal names %v by %+v, want the stored mark %v by user alice", body.At, body.By, at)
	}
	if cache := response.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store so the browser can see a restore", cache)
	}
	restoredDocument(t, handler, document.ID)
	if live := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); live.Code != http.StatusOK {
		t.Fatalf("read after restore: %d %s, want 200", live.Code, live.Body.String())
	}
}

func roomSyncRemovals(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	const prefix = `envoy_dispatch_room_sync_sends_total{channel="dispatch_doc_removed"} `
	for line := range strings.SplitSeq(scrape(t, registry), "\n") {
		if value, found := strings.CutPrefix(line, prefix); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

// A removal of an untouched document counts the announcement that closes every process's room of
// it on the server's own registry once its transaction has committed, and a removal whose commit
// Postgres refuses after that announcement (a deferred trigger on the artifact.removed it
// appends) counts nothing.
func TestARemovalCountsItsRoomSyncSendOnceItCommits(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, metrics: registry})
	issue := createInteractionIssue(t, handler, "TEST", "Removed documents", "# Spec\n")
	removed := emptyDocument(t, handler, issue.Key, "Draft notes")
	refused := emptyDocument(t, handler, issue.Key, "Refused notes")
	seedExec(t, database, "the refusal of the second removal at its commit", `
		create function refuse_removal() returns trigger language plpgsql as $$
		begin
			if new.type = 'artifact.removed' and strpos(new.payload::text, '`+refused.ID+`') > 0 then
				raise exception 'the test refuses this removal at its commit';
			end if;
			return new;
		end $$;
		create constraint trigger refuse_removal after insert on events
			deferrable initially deferred for each row execute function refuse_removal();
	`)
	before := roomSyncRemovals(t, registry)

	removedDocument(t, handler, removed.ID)
	if rose := roomSyncRemovals(t, registry) - before; rose != 1 {
		t.Fatalf("the removal raised the dispatch_doc_removed sends by %d, want 1", rose)
	}
	if response := removeDocument(t, handler, refused.ID); response.Code < http.StatusInternalServerError {
		t.Fatalf("the removal refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
	}
	if rose := roomSyncRemovals(t, registry) - before; rose != 1 {
		t.Errorf("after a removal whose commit was refused the dispatch_doc_removed sends rose by %d in all, want the 1 of the committed removal", rose)
	}
}
