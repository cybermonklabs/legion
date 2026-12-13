package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// removeDocument sends DELETE /api/v1/artifacts/{id} as alice, a person whose own credential names
// no actor.
func removeDocument(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+artifactID, nil, "alice")
}

// removedDocument deletes a document that must be deleted, and fails the test when the delete does
// not answer 204 and no body.
func removedDocument(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	response := removeDocument(t, handler, artifactID)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("delete document %s: status=%d body=%s, want 204 and no body", artifactID, response.Code, response.Body.String())
	}
}

// restoredDocument restores a document as alice through POST /api/v1/artifacts/{id}/restores, and
// answers the document the restore answers, failing the test where it is not 200 or not live.
func restoredDocument(t *testing.T, handler http.Handler, artifactID string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/restores", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("restore document %s: status=%d body=%s, want 200", artifactID, response.Code, response.Body.String())
	}
	restored := decodeBody[model.Artifact](t, response)
	if restored.ID != artifactID || restored.DeletedAt != nil || restored.DeletedBy != nil {
		t.Fatalf("restore document %s answered %s, want the document live", artifactID, response.Body.String())
	}
	return restored
}

// emptyDocument makes one of the issue's documents by typing a title: the JSON create with no
// content.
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

// emptyProjectDocument makes one of the project's own documents from its name alone, never
// written in.
func emptyProjectDocument(t *testing.T, handler http.Handler, project, name string) model.Artifact {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]any{"name": name}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("make the project document %q with no content: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return decodeBody[uploadedArtifact](t, response).Artifact
}

// issueIn files one more issue of project, past the near-copy gate, and answers its key.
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

// deletedMark is the deleted mark the document's row of artifact_deletions holds: its time and its
// actor, both nil for a live document, one with no row there among them.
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

// requireDeletedBy fails unless the document's row is marked deleted by the actor of kind and id.
func requireDeletedBy(t *testing.T, database *store.Store, artifactID, kind, id string) {
	t.Helper()
	at, by := deletedMark(t, database, artifactID)
	if at == nil || by == nil || by.Kind != kind || by.ID != id {
		t.Fatalf("the mark of %s is at %v by %+v, want it deleted by %s %s", artifactID, at, by, kind, id)
	}
}

// requireLive fails unless the document's row carries no deleted mark.
func requireLive(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if at, by := deletedMark(t, database, artifactID); at != nil || by != nil {
		t.Fatalf("the mark of %s is at %v by %+v, want the document live", artifactID, at, by)
	}
}

// documentMarkEvent is one artifact.removed or artifact.restored of a document as the log holds it: its
// owner, its actor and its payload.
type documentMarkEvent struct {
	IssueKey   *string
	ArtifactID *string
	Actor      model.Actor
	Payload    json.RawMessage
}

// documentMarkEvents is every eventType event whose payload names the document artifactID, in the order
// the log holds them.
func documentMarkEvents(t *testing.T, database *store.Store, eventType, artifactID string) []documentMarkEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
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

// requireMarkWriteRefused fails unless response is status with code, its message holding each of words.
func requireMarkWriteRefused(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string, words ...string) {
	t.Helper()
	refusal := decodeBody[refusedWrite](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	for _, word := range words {
		if !strings.Contains(refusal.Error, word) {
			t.Fatalf("%s: the refusal %q does not say %q", what, refusal.Error, word)
		}
	}
}

// deleteCredential is one writer of a document's project, as it sends a delete or a restore:
// send serves method at path, and kind and id are the actor the mark and the event record.
type deleteCredential struct {
	name     string
	send     func(t *testing.T, method, path string) *httptest.ResponseRecorder
	kind, id string
}

// TestTheDeleteTakesEveryWriterOfTheProject: any credential that may write a document's project
// deletes the document, with no scope of its own: the deployment's shared agent token naming its
// session in the body, a token the broker issued that proves its session, and a person's own
// credential. Each deletes a document of an open issue, a document of a closed issue, a project's
// document written in and a project's document never written in, at /api/v1 and at /api/v2, and
// each delete answers 204 and marks the row deleted by that writer. A read-only token is refused
// 403 READ_ONLY_TOKEN by both deletes and both restores, and a token of another project 403
// PROJECT_SCOPE for a document of a private project it does not name; each refused document stays
// live.
func TestTheDeleteTakesEveryWriterOfTheProject(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	open := createInteractionIssue(t, rig.handler, brokerTestProject, "Documents every writer deletes", "The spec.\n").Key
	closed := issueIn(t, rig.handler, brokerTestProject, "A closed issue's documents")
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.broker.Says(sessionToken, liveNamedToken(caller.jkt))

	credentials := []deleteCredential{
		{
			name: "the shared agent token naming its session", kind: "session", id: sessionActor()["id"].(string),
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": sessionActor()})
			},
		},
		{
			name: "a broker token proving its session", kind: "session", id: brokerTestSession,
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, method, path, sessionToken, nil))
			},
		},
		{
			name: "a person's own credential", kind: "user", id: "alice",
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, method, path, nil, "alice")
			},
		},
	}
	type deletable struct {
		what     string
		document model.Artifact
		version  string
	}
	var documents [][]deletable
	for index := range credentials {
		name := fmt.Sprintf("%d", index)
		documents = append(documents, []deletable{
			{"a document of an open issue", uploadDocument(t, rig.handler, "/api/v1/issues/"+open, "open-"+name+".md", "# Open\n\nWritten in.\n").Artifact, "v1"},
			{"a document of a closed issue", uploadDocument(t, rig.handler, "/api/v1/issues/"+closed, "closed-"+name+".md", "# Closed\n\nWritten in.\n").Artifact, "v2"},
			{"a project's document written in", createProjectDocument(t, rig.handler, brokerTestProject, "written-"+name+".md", "# Written\n\nWritten in.\n"), "v1"},
			{"a project's document never written in", emptyProjectDocument(t, rig.handler, brokerTestProject, "Untouched "+name), "v2"},
		})
	}
	closeIssue(t, rig.handler, closed)

	for index, credential := range credentials {
		t.Run(credential.name, func(t *testing.T) {
			for _, document := range documents[index] {
				response := credential.send(t, http.MethodDelete, "/api/"+document.version+"/artifacts/"+document.document.ID)
				if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
					t.Fatalf("delete %s at /api/%s: status=%d body=%s, want 204 and no body",
						document.what, document.version, response.Code, response.Body.String())
				}
				requireDeletedBy(t, rig.database, document.document.ID, credential.kind, credential.id)
			}
		})
	}

	t.Run("a read-only token", func(t *testing.T) {
		reader := newBrokerCaller(t)
		const readOnly = "a-read-only-token"
		rig.broker.Says(readOnly, readOnlyToken(reader.jkt))
		document := uploadDocument(t, rig.handler, "/api/v1/issues/"+open, "read-only.md", "# Kept\n\nWritten in.\n").Artifact
		for _, request := range []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/artifacts/" + document.ID},
			{http.MethodDelete, "/api/v2/artifacts/" + document.ID},
			{http.MethodPost, "/api/v1/artifacts/" + document.ID + "/restores"},
			{http.MethodPost, "/api/v2/artifacts/" + document.ID + "/restores"},
		} {
			requireMarkWriteRefused(t, request.method+" "+request.path+" with a read-only token",
				rig.serve(reader.presenting(t, request.method, request.path, readOnly, nil)),
				http.StatusForbidden, apicode.ReadOnlyToken.V1Name())
			requireLive(t, rig.database, document.ID)
		}
	})

	t.Run("a token of another project", func(t *testing.T) {
		private := createInteractionIssue(t, rig.handler, "PRV", "A private project's issue", "The spec.\n").Key
		document := uploadDocument(t, rig.handler, "/api/v1/issues/"+private, "private.md", "# Private\n\nWritten in.\n").Artifact
		seedExec(t, rig.database, "the other project made private", `
			update projects set owner = 'alice', visibility = 'private' where key = 'PRV'
		`)
		for _, request := range []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/artifacts/" + document.ID},
			{http.MethodDelete, "/api/v2/artifacts/" + document.ID},
			{http.MethodPost, "/api/v1/artifacts/" + document.ID + "/restores"},
			{http.MethodPost, "/api/v2/artifacts/" + document.ID + "/restores"},
		} {
			requireMarkWriteRefused(t, request.method+" "+request.path+" with a token of "+brokerTestProject,
				rig.serve(caller.presenting(t, request.method, request.path, sessionToken, nil)),
				http.StatusForbidden, apicode.ProjectScope.V1Name())
			requireLive(t, rig.database, document.ID)
		}
	})
}

// TestTheDeleteAndTheRestoreRecordTheirActor: the delete and the restore record the session the
// credential proves, the session the body's actor names under the shared agent token, the person
// whose own credential names no actor, and that same person where their credential names an actor
// all the same, as correctionActor answers a comment's delete. Each records its actor in the row's
// mark, on the one artifact.removed the delete appends and on the one artifact.restored the
// restore appends, and both events go to the issue's history.
func TestTheDeleteAndTheRestoreRecordTheirActor(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Who deletes a document", "The spec.\n").Key
	caller := newBrokerCaller(t)
	const sessionToken = "a-token-that-proves-its-session"
	rig.broker.Says(sessionToken, liveNamedToken(caller.jkt))
	other := map[string]any{"kind": "session", "id": "ses-other"}

	for _, credential := range []deleteCredential{
		{
			name: "a broker token proving its session, with no body", kind: "session", id: brokerTestSession,
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return rig.serve(caller.presenting(t, method, path, sessionToken, nil))
			},
		},
		{
			name: "the shared agent token naming ses-other", kind: "session", id: "ses-other",
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": other})
			},
		},
		{
			name: "a person's own credential, with no body", kind: "user", id: "alice",
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, method, path, nil, "alice")
			},
		},
		{
			name: "a person's own credential naming an actor", kind: "user", id: "alice",
			send: func(t *testing.T, method, path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, method, path, map[string]any{"actor": other}, "alice")
			},
		},
	} {
		t.Run(credential.name, func(t *testing.T) {
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, strings.ReplaceAll(credential.name, " ", "-")+".md",
				"# Notes\n\nWritten in.\n").Artifact
			if deleted := credential.send(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID); deleted.Code != http.StatusNoContent {
				t.Fatalf("delete: status=%d body=%s, want 204", deleted.Code, deleted.Body.String())
			}
			requireDeletedBy(t, rig.database, document.ID, credential.kind, credential.id)
			restored := credential.send(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/restores")
			if answer := decodeBody[model.Artifact](t, restored); restored.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil {
				t.Fatalf("restore: status=%d body=%s, want 200 with the document live", restored.Code, restored.Body.String())
			}
			requireLive(t, rig.database, document.ID)
			for _, eventType := range []string{"artifact.removed", "artifact.restored"} {
				events := documentMarkEvents(t, rig.database, eventType, document.ID)
				if len(events) != 1 || events[0].Actor.Kind != credential.kind || events[0].Actor.ID != credential.id ||
					events[0].IssueKey == nil || *events[0].IssueKey != issue || events[0].ArtifactID != nil {
					t.Fatalf("the %s events of %s are %+v, want one on %s's history by %s %s", eventType, document.ID, events, issue,
						credential.kind, credential.id)
				}
			}
		})
	}
}

// documentRowCounts counts, for the document artifactID whose reference key is refKey, what each
// table holds of it: its versions, its stored updates, the comments and asks anchored in it or
// written into it, its reviews, the check results naming it, its read marks, and the links to it
// from another document's blocks and from its own blocks. A delete keeps every one of them.
func documentRowCounts(t *testing.T, database *store.Store, artifactID, refKey string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, read := range []struct {
		what, query, arg string
	}{
		{"versions", `select count(*)::int from artifact_versions where artifact_id::text = $1`, artifactID},
		{"stored updates", `select count(*)::int from doc_updates where artifact_id::text = $1`, artifactID},
		{"comments", `select count(*)::int from comments where artifact_id::text = $1 or anchor->>'artifact_id' = $1`, artifactID},
		{"asks", `select count(*)::int from asks where artifact_id::text = $1 or block_artifact_id::text = $1`, artifactID},
		{"reviews", `select count(*)::int from artifact_reviews where artifact_id::text = $1`, artifactID},
		{"check results", `select count(*)::int from check_results where check_artifact_id::text = $1`, artifactID},
		{"read marks", `select count(*)::int from user_document_reads where artifact_id::text = $1`, artifactID},
		{"links to it", `select count(*)::int from block_refs where to_kind = 'artifact' and to_id = $1`, refKey},
		{"links from it", `select count(*)::int from block_refs where artifact_id::text = $1`, artifactID},
	} {
		var count int
		if err := database.Pool.QueryRow(context.Background(), read.query, read.arg).Scan(&count); err != nil {
			t.Fatalf("count the %s of %s: %v", read.what, artifactID, err)
		}
		counts[read.what] = count
	}
	return counts
}

// TestTheDeleteKeepsTheRowsAndMarksThem: a delete keeps every row of the document - its two
// versions, its stored updates, a comment and an ask on it, a review, a check result, a read mark,
// a link to it from another document and a link from it - and marks its own row with the time and
// the person who deleted it. It appends one artifact.removed, to the issue's history for an issue's
// document and to the document's own events for a project's document, whose row also stays; the
// payload is the document as it stood, with no mark.
func TestTheDeleteKeepsTheRowsAndMarksThem(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "KEEP", "A document whose rows stay", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe first version. See dispatch://"+issue+".\n")
	document := uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe second version. See dispatch://"+issue+".\n").Artifact
	seedExec(t, database, "a comment anchored in the document", `
		insert into comments (issue_key, author, body, anchor)
		values ($1, '{"kind":"user","id":"alice"}', 'A remark on the design.', jsonb_build_object('artifact_id', $2::text))
	`, issue, document.ID)
	// Resolved, so the delete, which withdraws an open ask (withdrawDocumentAsks) and reads the
	// event that opened it, leaves this row, which no ask.opened opened, as it stands.
	seedExec(t, database, "a resolved ask written back as a question block", `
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
	before := documentRowCounts(t, database, document.ID, document.RefKey)
	for _, what := range []string{"versions", "comments", "asks", "reviews", "check results", "read marks", "links to it", "links from it"} {
		if before[what] == 0 {
			t.Fatalf("the document holds no %s before its delete, so the census below proves nothing of them: %v", what, before)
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

// TestTheDeleteRefusesThePrimaryAndARoleDocument: the issue's primary document and a document that
// plays a role, the issue's plan.md, are refused 409 ARTIFACT_NOT_DELETABLE by both deletes, each
// refusal saying why, and each stays live with no artifact.removed appended.
func TestTheDeleteRefusesThePrimaryAndARoleDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "KEPT", "Documents the issue keeps", "The spec.\n")
	plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nBuild it.\n").Artifact
	for _, refused := range []struct {
		what, id, why string
	}{
		{"the issue's spec", issue.PrimaryArtifactID, "it is the issue's primary document"},
		{"the issue's plan.md", plan.ID, "it plays the " + model.ArtifactRolePlan + " role"},
	} {
		for _, version := range []string{"v1", "v2"} {
			requireMarkWriteRefused(t, "delete "+refused.what+" at /api/"+version,
				dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+refused.id, nil, "alice"),
				http.StatusConflict, apicode.ArtifactNotDeletable.V1Name(), refused.why)
		}
		requireLive(t, database, refused.id)
		if removals := documentMarkEvents(t, database, "artifact.removed", refused.id); len(removals) != 0 {
			t.Fatalf("%s holds the artifact.removed events %+v after the refusals, want none", refused.what, removals)
		}
	}
}

// TestTheDeleteRefusesADecisionsDocumentTheStepStillOwes: an issue's decisions.md that the
// decisions step has not yet moved into the spec, in each shape decisions_documents() selects -
// one that plays the role decisions, and one with no role under the slug decisions-md, as a build
// older than the role stored it - is refused 409 ARTIFACT_NOT_DELETABLE by both deletes, the
// refusal saying the step has not yet moved it into the spec, and stays live with no
// artifact.removed appended. The routes of this release refuse a new decisions.md, so each is
// seeded below them. Once the step has converted and retired it (docs.RetireDocument), the delete
// takes it: 204, and its row is marked deleted.
func TestTheDeleteRefusesADecisionsDocumentTheStepStillOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "OWED")
	for _, shape := range []struct {
		what string
		role bool
	}{
		{"a decisions.md that plays the decisions role", true},
		{"a decisions.md with no role under the slug decisions-md", false},
	} {
		issue := issueIn(t, handler, "OWED", "Decided in "+shape.what)
		decisions := seedDecisionsDocument(t, database, documents, issue, "# Decisions\n\n## Transport\n\nHTTP it is.\n")
		if !shape.role {
			if _, err := database.Pool.Exec(ctx, `update artifacts set role = null where id = $1`, decisions); err != nil {
				t.Fatalf("clear the stored role of %s: %v", shape.what, err)
			}
		}
		for _, version := range []string{"v1", "v2"} {
			requireMarkWriteRefused(t, "delete "+shape.what+" at /api/"+version,
				dispatchRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+decisions, nil, "alice"),
				http.StatusConflict, apicode.ArtifactNotDeletable.V1Name(), "the decisions step has not yet moved it into the spec")
		}
		requireLive(t, database, decisions)
		if removals := documentMarkEvents(t, database, "artifact.removed", decisions); len(removals) != 0 {
			t.Fatalf("%s holds the artifact.removed events %+v after the refusals, want none", shape.what, removals)
		}

		retireTestDocument(t, database, decisions)
		removedDocument(t, handler, decisions)
		requireDeletedBy(t, database, decisions, "user", "alice")
	}
}

// TestTheDeleteRefusesAFile: an image, a file and a file of an agent's conversation are no
// document, so both deletes and both restores refuse each 400 ARTIFACT_KIND_MISMATCH, and each
// stays as it was.
func TestTheDeleteRefusesAFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "FILE", "Files the delete refuses", "The spec.\n").Key
	image := uploadImage(t, handler, issue, "diagram.png", "pixels").Artifact
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "data.txt"},
		"data.txt", "text/plain", []byte("Some data.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	file := decodeBody[uploadedArtifact](t, uploaded).Artifact
	sent := multipartRequest(t, handler, "/api/v1/agents/session-delete-files/artifacts", map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("A report.\n"), "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("upload a file to an agent's conversation: status=%d body=%s", sent.Code, sent.Body.String())
	}
	conversation := decodeBody[uploadedArtifact](t, sent).Artifact
	for _, refused := range []struct {
		what string
		id   string
	}{
		{"an image", image.ID}, {"a file", file.ID}, {"a file of an agent's conversation", conversation.ID},
	} {
		for _, request := range []struct{ method, path string }{
			{http.MethodDelete, "/api/v1/artifacts/" + refused.id},
			{http.MethodDelete, "/api/v2/artifacts/" + refused.id},
			{http.MethodPost, "/api/v1/artifacts/" + refused.id + "/restores"},
			{http.MethodPost, "/api/v2/artifacts/" + refused.id + "/restores"},
		} {
			requireMarkWriteRefused(t, request.method+" "+request.path+" of "+refused.what,
				dispatchRequest(t, handler, request.method, request.path, nil, "alice"),
				http.StatusBadRequest, apicode.ArtifactKindMismatch.V1Name(), "only a document of an issue or a project")
		}
		requireLive(t, database, refused.id)
	}
}

// TestASecondDeleteAppendsNoEvent: a delete of a deleted document answers 204 at both versions,
// leaves the first delete's mark as it was and appends no second artifact.removed.
func TestASecondDeleteAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TWICE", "A document deleted twice", "The spec.\n").Key
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	removedDocument(t, handler, document.ID)
	firstAt, firstBy := deletedMark(t, database, document.ID)
	for _, version := range []string{"v1", "v2"} {
		again := sessionRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+document.ID,
			map[string]any{"actor": sessionActor()})
		if again.Code != http.StatusNoContent || again.Body.Len() != 0 {
			t.Fatalf("a second delete at /api/%s: status=%d body=%s, want 204 and no body", version, again.Code, again.Body.String())
		}
	}
	at, by := deletedMark(t, database, document.ID)
	if at == nil || !at.Equal(*firstAt) || by == nil || by.Kind != firstBy.Kind || by.ID != firstBy.ID {
		t.Fatalf("after the second deletes the mark is at %v by %+v, want the first delete's, at %v by %+v", at, by, firstAt, firstBy)
	}
	if removals := documentMarkEvents(t, database, "artifact.removed", document.ID); len(removals) != 1 {
		t.Fatalf("the document holds %d artifact.removed events, want the first delete's one: %+v", len(removals), removals)
	}
}

// TestARestoreOfALiveDocumentChangesNothing: a restore of a live document answers 200 with the
// document at both versions, writes nothing and appends no artifact.restored. A restore of a
// deleted one clears the mark and appends one artifact.restored, whose payload is the document's
// row as the restore leaves it, with no versions, no approval and no mark, as artifact.removed
// carries it, while the answer carries the versions; a second restore of the restored document
// appends no second one.
func TestARestoreOfALiveDocumentChangesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "BACK", "A document restored", "The spec.\n").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nThe first version.\n")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nThe second version.\n").Artifact
	for _, version := range []string{"v1", "v2"} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+document.ID+"/restores", nil, "alice")
		answer := decodeBody[model.Artifact](t, response)
		if response.Code != http.StatusOK || answer.ID != document.ID || answer.DeletedAt != nil || len(answer.Versions) != 2 {
			t.Fatalf("restore the live document at /api/%s: status=%d body=%s, want 200 with the document and its two versions",
				version, response.Code, response.Body.String())
		}
	}
	requireLive(t, database, document.ID)
	if restorations := documentMarkEvents(t, database, "artifact.restored", document.ID); len(restorations) != 0 {
		t.Fatalf("a restore of a live document appended %+v, want nothing", restorations)
	}

	removedDocument(t, handler, document.ID)
	restored := restoredDocument(t, handler, document.ID)
	if len(restored.Versions) != 2 {
		t.Fatalf("the restore answered %d versions, want the document's two", len(restored.Versions))
	}
	restoredDocument(t, handler, document.ID)
	requireLive(t, database, document.ID)
	restorations := documentMarkEvents(t, database, "artifact.restored", document.ID)
	if len(restorations) != 1 {
		t.Fatalf("the document holds %d artifact.restored events, want the one restore of the deleted document's: %+v", len(restorations), restorations)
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
		t.Fatalf("the artifact.restored payload is %s, want the document's row with no versions, no approval and no mark", restorations[0].Payload)
	}
}

// TestTheTextReadsAnswerTheDocumentsCountOfDeletes: each text route answers delete_count beside
// the markdown, 0 for a document never deleted - the member is there, not omitted - and one more
// for each delete, which the restore leaves as it is. The dashboard carries it on the document
// socket it opens next, and the socket closes a page whose count is below the document's.
func TestTheTextReadsAnswerTheDocumentsCountOfDeletes(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "COUNT", "A document deleted twice", "The spec.\n").Key
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", "# Design\n\nWritten in.\n").Artifact
	routes := []string{
		"/api/v1/artifacts/" + document.ID + "/text",
		"/api/v1/issues/" + issue + "/artifacts/" + document.Slug + "/text",
	}
	requireCount := func(want string) {
		t.Helper()
		for _, route := range routes {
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

	requireCount("0")
	for deletes := 1; deletes <= 2; deletes++ {
		removedDocument(t, handler, document.ID)
		restoredDocument(t, handler, document.ID)
		requireCount(strconv.Itoa(deletes))
	}
}

// TestADeletedDocumentsRefusalNamesWhoAndWhenAndTheRestore: the refusal every route gives a
// deleted document (artifactDeletedError) is answered 410 ARTIFACT_DELETED with the mark beside
// the code and the message - when, and who - and the message names the document, who deleted it,
// when, and dispatch artifact-restore. It carries Cache-Control: no-store, since a browser keeps a
// 410 with none as fresh for ever and would read a restored document as deleted. A live document
// is refused nothing.
func TestADeletedDocumentsRefusalNamesWhoAndWhenAndTheRestore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 14, 23, 32, 0, time.UTC)
	document := model.Artifact{ID: "0193b4c2-7d1e-7a00-8000-000000000001", Slug: "design-md", Name: "design.md", Kind: "doc"}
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
	for _, word := range []string{"design-md", "design.md", "session ses-other", "2026-11-30T14:23:32Z", "dispatch artifact-restore"} {
		if !strings.Contains(body.Error, word) {
			t.Fatalf("the refusal's message %q does not say %q", body.Error, word)
		}
	}
}

// Two document services run against one database, as two Dispatch processes do, and both hold a
// room of the same document. The delete goes through the first of them, and both rooms close: the
// delete's own transaction announces it to every process (docs.AnnounceDocumentRemoved), so the
// second process closes its room, and the deleting process evicts its own after the commit. Each
// person who held the room open has their socket closed, no append of either room reaches the
// database after the delete, and the document's row stays, marked. A build that evicts only on the
// deleting process fails here.
//
// A third process then holds a room of a second document with its notification hub between
// connections: the announcement reaches that process never, and the room goes when its next
// LISTEN stands, through the removal lane's own pass, which reads the rows of this process's rooms
// and finds this one deleted (docs.Service.recheckRemovedRooms). The catch-up lane's sweep closes
// none here, since the delete keeps the document's stored history. A build whose pass reads a
// deleted row as a live one keeps a resident room over a deleted document for the rest of that
// process's life.
//
// The deleting and the second process run their document services' timers on fake clocks at
// production's settle delay, which only the test's waits move: the wait for each process's room
// moves that process's clock, and once the rooms have closed the test runs every settlement
// either process still has armed (settleArmed) before it reads that neither process took the
// room up again. The third process settles past the run (pastTheRun): no wait of the test needs a
// settlement of it.
func TestADeletedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	deletingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: deletingClock})
	deleting, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	runDocumentRoomSync(t, database, deleting)
	// The second process: a document service of its own on a second pool, as cmd/dispatch runs
	// one, hearing the first's announcements over the database alone.
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Request: storetest.Request(t, secondStore), Identity: headerIdentity(secondStore), Clock: holdingClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	runDocumentRoomSync(t, secondStore, holding)

	issue := createInteractionIssue(t, handler, "ROOM", "A document two processes hold", "The spec.\n")
	document := emptyDocument(t, handler, issue.Key, "Room notes")

	// A person opens the document on the second process, which loads its room there: the room a
	// delete on the other process must close.
	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	// Each process is read holding a room of the document, so what is said of the two rooms after
	// the delete is said of rooms that existed. The deleting process loads its own in the
	// settlement the document's making armed on its clock, which the wait runs by moving that
	// clock (awaitSettledOn), as time passing would; the second loaded its own for the socket. A
	// room query that settlement asks of the second process is answered at once, since the second
	// process's room holds nothing it has not stored.
	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the deleting process", service: deleting, clock: deletingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if _, err := process.service.Text(ctx, document.ID); err != nil {
			t.Fatalf("%s reads the live document: %v", process.what, err)
		}
		awaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the delete must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}
	appends := documentAppendCount(t, database, document.ID)

	removedDocument(t, handler, document.ID)

	// The second process hears the delete over the database and closes its room. The wait is for
	// the notification's trip, not for a retry: nothing announces this twice.
	testwait.Until(t, fmt.Sprintf("the second process to close its room of the deleted document %s (the rooms it holds)", document.ID),
		func() ([]string, bool) {
			rooms := holding.ResidentRooms()
			return rooms, !slices.Contains(rooms, document.ID)
		})
	if rooms := deleting.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the deleting process still holds the room of %s: %v", document.ID, rooms)
	}
	// The person who held it open on the second process is left holding no live room: the close
	// takes their socket with it.
	waitForDocumentConnectionClose(t, connection)
	// No append of either room reached the database after the delete, and neither process takes
	// the room up again. Every settlement either process still had armed at the delete runs now,
	// with each one those arm in their turn (settleArmed), so a timer an eviction left armed has
	// fired, and its settlement returned, before the one read below: doc_updates holds what it
	// held before the delete, and no room of the document is resident anywhere. A room query such
	// a settlement asks of the other process is answered at once, by a process that holds no room
	// of the document settled, and the clocks move one at a time, so no wait for an answer rests
	// on a move of the other clock.
	settleArmed(t, "the settlements the two processes had armed at the delete to run", deletingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) != appends ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(deleting.ResidentRooms(), document.ID) {
		t.Fatalf("after the delete of %s the store holds %d appends of it, want the %d it held before; the second process holds the rooms %v and the deleting process %v",
			document.ID, documentAppendCount(t, database, document.ID), appends, holding.ResidentRooms(), deleting.ResidentRooms())
	}
	requireDeletedBy(t, database, document.ID, "user", "alice")

	// The third case: every process that holds a room, and not every process listening when the
	// delete commits. A third process holds a room of a second document while its notification
	// hub is between connections, so the announcement reaches it never; the removal lane's pass
	// after its next LISTEN reads the room's row deleted and closes it.
	second := emptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Request: storetest.Request(t, thirdStore), Identity: headerIdentity(thirdStore), Settle: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	// The hub's first dial fails and every later one waits on through, so this process hears
	// nothing until the test lets it dial, as TestAnIssueClosedWhileTheListenerWasDownClosesItsRoomsOnTheReconnect
	// drives the issue-open lane.
	through := make(chan struct{})
	var dials atomic.Int32
	dial := documentListenerDial(thirdStore, third)
	listening := runDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	// A person opens the document on the third process, which loads its room there; a cold read
	// would load none.
	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+second.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if _, err := third.Text(ctx, second.ID); err != nil {
		t.Fatalf("the third process reads the live document: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the delete must close (the rooms it holds)", second.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, second.ID)
		})

	removedDocument(t, handler, second.ID)

	// The announcement was sent while the third process had no connection, so it reached nobody
	// there and is never sent again. Its hub is let through, and its LISTEN is waited for: what
	// closes the room now is the pass that LISTEN runs.
	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was deleted, to close "+
		"its room of it once its LISTEN stood again: else it holds a resident room over a deleted document (the rooms it holds)",
		second.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, second.ID)
	})
	waitForDocumentConnectionClose(t, thirdConnection)
	requireDeletedBy(t, database, second.ID, "user", "alice")
}

// documentAppendCount is how many stored appends the database holds of a document's room.
func documentAppendCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var appends int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::int from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&appends); err != nil {
		t.Fatalf("count the document's stored appends: %v", err)
	}
	return appends
}

// heldDeleteClose is a document service whose delete's own close of the document's room
// (docs.API's CloseDeletedRoom, which deleteArtifactAs calls once the delete has committed) says
// it was reached and then waits until release closes. The test makes one delete.
type heldDeleteClose struct {
	*docs.Service
	reached chan struct{}
	release chan struct{}
}

func (held *heldDeleteClose) CloseDeletedRoom(ctx context.Context, artifactID string) error {
	close(held.reached)
	<-held.release
	return held.Service.CloseDeletedRoom(ctx, artifactID)
}

// The delete closes the deleting process's room of its document after its commit
// (deleteArtifactAs), and that close can come late. Here it is held from the commit until the
// document has been restored and a person has opened it again, which loads a room of the live
// document. The late close reads the document live, under its owner's lock, and closes nothing:
// the room stays resident, its browser's socket open and served. A close that took whatever room
// the name held, as the delete's own close did before it read the mark, closed the restored
// document's room under that person.
func TestADeletesLateCloseLeavesTheRestoredDocumentsRoomOpen(t *testing.T) {
	t.Parallel()
	held := &heldDeleteClose{reached: make(chan struct{}), release: make(chan struct{})}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		held.Service = docs.New(docs.Deps{Store: database, Request: storetest.Request(t, database), Identity: headerIdentity(database), Settle: time.Hour})
		testcleanup.Add(t, func() { _ = held.Service.Shutdown(context.Background()) })
		return held
	})
	// Registered after the service's shutdown, so it runs first: a row that fails while the close
	// is held leaves no delete waiting on it.
	let := sync.OnceFunc(func() { close(held.release) })
	testcleanup.Add(t, let)
	issue := createInteractionIssue(t, handler, "LATE", "A document restored before its delete's close", "The spec.\n")
	document := emptyDocument(t, handler, issue.Key, "Late notes")

	request := newDispatchRequest(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
	deleted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		deleted <- response
	}()
	testwait.Receive(t, "the delete to commit and reach its close of the document's room", held.reached)

	restoredDocument(t, handler, document.ID)
	peer := connectBrowserPeer(t, held.Service, document.ID)
	if rooms := held.ResidentRooms(); !slices.Contains(rooms, document.ID) {
		t.Fatalf("no room of %s is resident after a person opened the restored document: the rooms held are %v", document.ID, rooms)
	}

	let()
	if response := testwait.Receive(t, "the delete to answer once its close has returned", deleted); response.Code != http.StatusNoContent {
		t.Fatalf("delete document %s: status=%d body=%s, want 204", document.ID, response.Code, response.Body.String())
	}
	if rooms := held.ResidentRooms(); !slices.Contains(rooms, document.ID) {
		t.Fatalf("the delete's late close closed the room of %s, which its restore had brought back and a person had "+
			"opened since: the rooms held are %v", document.ID, rooms)
	}
	// The room answers the person's browser after the close: its socket is still served.
	peer.barrier(t)
}

// TestAProjectDocumentAskOrCommentCreateRefusesADeleteThatCommitsBeforeTheLock: the four project
// document creates (POST /api/v1 and /api/v2 /artifacts/{id}/asks and /comments) read the
// document's deleted mark from the pool before taking its owner lock, and an unanchored create has
// no anchor read under that lock. Holding the document's owner lock while the create runs lets its
// pool read see the live document and queue behind the lock, where the delete marks the document
// and commits; once the lock frees, the create's locked owner check must read the mark and refuse
// 410 ARTIFACT_DELETED without inserting an ask, a comment or an event.
func TestAProjectDocumentAskOrCommentCreateRefusesADeleteThatCommitsBeforeTheLock(t *testing.T) {
	t.Parallel()
	for _, create := range []struct {
		name  string
		path  string
		body  map[string]any
		table string
	}{
		{
			name:  "v1 ask",
			path:  "/api/v1/artifacts/%s/asks",
			body:  map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}},
			table: "asks",
		},
		{
			name:  "v2 ask",
			path:  "/api/v2/artifacts/%s/asks",
			body:  map[string]any{"question": "Which store?", "options": []map[string]any{{"label": "Postgres"}, {"label": "Files"}}},
			table: "asks",
		},
		{
			name:  "v1 comment",
			path:  "/api/v1/artifacts/%s/comments",
			body:  map[string]any{"body": "A comment that races a delete."},
			table: "comments",
		},
		{
			name:  "v2 comment",
			path:  "/api/v2/artifacts/%s/comments",
			body:  map[string]any{"body": "A comment that races a delete."},
			table: "comments",
		},
	} {
		t.Run(create.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{})
			createInteractionIssue(t, handler, "DELR", "Delete race project", "The spec.\n")
			doc := createProjectDocument(t, handler, "DELR", "notes.md", "# Notes\n\nLive text.\n")
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := store.LockOwner(ctx, tx, store.ArtifactOwner(doc.ID)); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}

			callHandler, callPID := oneConnectionHandler(t, deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- dispatchRequest(t, callHandler, http.MethodPost, fmt.Sprintf(create.path, doc.ID), create.body, "alice")
			}()
			if response, early := storetest.WaitForQueuedBehind(t, tx, callPID, answered); early {
				t.Fatalf("%s answered %d before it queued behind the document's owner lock: %s", create.name, response.Code, response.Body.String())
			}

			// Mark the document deleted under the held owner lock, as DELETE /artifacts/{id} does,
			// and commit so the waiting create sees the committed mark the moment it acquires the lock.
			if _, err := tx.Exec(ctx, `
				insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1, now(), '{"kind": "user", "id": "alice"}')
				on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`,
				doc.ID); err != nil {
				t.Fatalf("mark %s deleted under the lock: %v", doc.ID, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the delete mark: %v", err)
			}

			response := testwait.Receive(t, "the "+create.name+" create once the document's owner lock was free", answered)
			requireDeletedAnswer(t, create.name+" racing a committed delete", response)

			var rows int
			if err := database.Pool.QueryRow(ctx,
				`select count(*)::int from `+create.table+` where artifact_id = $1`, doc.ID).Scan(&rows); err != nil {
				t.Fatalf("count %s rows of %s: %v", create.table, doc.ID, err)
			}
			if rows != 0 {
				t.Errorf("%s inserted %d row(s) in %s on a deleted document, want 0", create.name, rows, create.table)
			}
			var events int
			if err := database.Pool.QueryRow(ctx,
				`select count(*)::int from events where artifact_id = $1 and type in ('ask.opened', 'comment.created')`, doc.ID).Scan(&events); err != nil {
				t.Fatalf("count events of %s: %v", doc.ID, err)
			}
			if events != 0 {
				t.Errorf("%s appended %d event(s) on a deleted document, want 0", create.name, events)
			}
		})
	}
}

func documentMutationState(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
			'artifact', (select to_jsonb(a) from artifacts a where a.id = $1::uuid),
			'mark', (select to_jsonb(d) from artifact_deletions d where d.artifact_id = $1::uuid),
			'versions', (select jsonb_agg(to_jsonb(v) order by v.number) from artifact_versions v where v.artifact_id = $1::uuid),
			'asks', (select md5(coalesce(string_agg(to_jsonb(a)::text, '' order by a.id), '')) from asks a),
			'events', (select count(*) from events),
			'nodes', (select md5(coalesce(string_agg(to_jsonb(n)::text, '' order by n.kind, n.id), '')) from graph_nodes n),
			'tuples', (select md5(coalesce(string_agg(to_jsonb(g)::text, '' order by g.seq), '')) from graph_tuples g),
			'revisions', (select jsonb_agg(to_jsonb(r)) from question_document_revisions r where r.artifact_id = $1::uuid)
		)::text`, id).Scan(&state); err != nil {
		t.Fatalf("read the document mutation state: %v", err)
	}
	return state
}

func TestDocumentDeleteRestoreAndDeletedReadsKeepTheReadersSight(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{documentSocket: true})
	createTestProject(t, rig.handler, brokerTestProject, "PRIV")
	publicIssue := issueIn(t, rig.handler, brokerTestProject, "Visible deletion subject")
	privateIssue := issueIn(t, rig.handler, "PRIV", "Hidden deletion subject")
	makeRLSPrivate(t, rig.database, rig.served.deps.Events, "PRIV")
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create function document_mark_requires_request_role() returns trigger language plpgsql as $$
		begin
			if current_user <> 'dispatch_app' then raise exception 'document mark is not request-role work'; end if;
			return new;
		end $$;
		create trigger document_mark_requires_request_role before insert or update on artifact_deletions
			for each row execute function document_mark_requires_request_role()`); err != nil {
		t.Fatal(err)
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("document-writer", liveNamedToken(caller.jkt))
	const missingID = "00000000-0000-4000-8000-000000000099"
	service := rig.served.deps.Docs.(*docs.Service)
	socketServer := httptest.NewServer(service)
	testcleanup.Add(t, socketServer.Close)
	socket := func(login, id string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+id, nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, request)
		return response
	}
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []string{"issue", "project"} {
			t.Run(version+"/"+owner, func(t *testing.T) {
				publicBase, privateBase := "/api/v1/issues/"+publicIssue, "/api/v1/issues/"+privateIssue
				if owner == "project" {
					publicBase, privateBase = "/api/v1/projects/"+brokerTestProject, "/api/v1/projects/PRIV"
				}
				visible := uploadDocument(t, rig.handler, publicBase, "visible-"+version+".md", "# Visible\n\nThe retained document text.\n").Artifact
				hidden := uploadDocument(t, rig.handler, privateBase, "hidden-"+version+".md", "# Hidden\n\nPrivate retained text.\n").Artifact
				path := "/api/" + version + "/artifacts/"
				refuseAsMissing := func(method, suffix string) {
					t.Helper()
					awaitBackgroundWrites(t, rig.served)
					awaitSettledDocuments(t, rig.database)
					before := documentMutationState(t, rig.database, hidden.ID)
					missing := dispatchRequest(t, rig.handler, method, path+missingID+suffix, nil, "bob")
					response := dispatchRequest(t, rig.handler, method, path+hidden.ID+suffix, nil, "bob")
					if missing.Code != http.StatusNotFound || response.Code != missing.Code || response.Body.String() != missing.Body.String() {
						t.Fatalf("hidden document %s %s = %d %s, want missing's 404 %s",
							method, suffix, response.Code, response.Body.String(), missing.Body.String())
					}
					awaitBackgroundWrites(t, rig.served)
					if after := documentMutationState(t, rig.database, hidden.ID); after != before {
						t.Fatalf("hidden document refusal changed its mark, data, asks, event, graph or revision: before=%s after=%s", before, after)
					}
				}
				refuseAsMissing(http.MethodGet, "")
				refuseAsMissing(http.MethodDelete, "")
				refuseAsMissing(http.MethodPost, "/restores")
				beforeDelete := qmDocRevision(t, rig.database, hidden.ID)
				removedDocument(t, rig.handler, hidden.ID)
				requireDeletedBy(t, rig.database, hidden.ID, "user", "alice")
				if got := qmDocRevision(t, rig.database, hidden.ID); got <= beforeDelete {
					t.Fatalf("alice's request-role delete left question-map revision %d, want above %d", got, beforeDelete)
				}
				refuseAsMissing(http.MethodGet, "")
				refuseAsMissing(http.MethodDelete, "")
				refuseAsMissing(http.MethodPost, "/restores")
				hiddenSocket, missingSocket := socket("bob", hidden.ID), socket("bob", missingID)
				if hiddenSocket.Code != http.StatusNotFound || hiddenSocket.Code != missingSocket.Code || hiddenSocket.Body.String() != missingSocket.Body.String() {
					t.Fatalf("hidden deleted socket = %d %s, want missing's 404 %s",
						hiddenSocket.Code, hiddenSocket.Body.String(), missingSocket.Body.String())
				}
				full := dispatchRequest(t, rig.handler, http.MethodGet, path+hidden.ID, nil, "alice")
				requireDeletedAnswer(t, "full reader's deleted private document", full)
				if response := socket("alice", hidden.ID); response.Code != http.StatusNotFound {
					t.Fatalf("alice's still-deleted socket = %d %s, want native 404", response.Code, response.Body.String())
				}
				beforeRestore := qmDocRevision(t, rig.database, hidden.ID)
				aliceRestore := dispatchRequest(t, rig.handler, http.MethodPost, path+hidden.ID+"/restores", nil, "alice")
				if aliceRestore.Code != http.StatusOK {
					t.Fatalf("alice's request-role restore = %d %s, want 200", aliceRestore.Code, aliceRestore.Body.String())
				}
				if got := qmDocRevision(t, rig.database, hidden.ID); got <= beforeRestore {
					t.Fatalf("alice's request-role restore left question-map revision %d, want above %d", got, beforeRestore)
				}
				connection, _, err := dialLive(t, gws.DefaultDialer,
					"ws"+strings.TrimPrefix(socketServer.URL, "http")+"/ws/doc/"+hidden.ID+"?delete_count=0",
					http.Header{"X-Dispatch-User": []string{"alice"}})
				if err != nil {
					t.Fatalf("alice's stale-count socket upgrade: %v", err)
				}
				deadline, _ := testwait.Context(t).Deadline()
				_ = connection.SetReadDeadline(deadline)
				_, frame, closeErr := connection.ReadMessage()
				_ = connection.Close()
				var closed *gws.CloseError
				if !errors.As(closeErr, &closed) || closed.Code != 4410 {
					t.Fatalf("alice's stale-count socket first frame=%q error=%v, want 4410 before sync", frame, closeErr)
				}
				awaitSettledDocuments(t, rig.database)
				kept := documentRowCounts(t, rig.database, visible.ID, visible.RefKey)
				removed := rig.serve(caller.presenting(t, http.MethodDelete, path+visible.ID, "document-writer", nil))
				if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
					t.Fatalf("admitted agent delete = %d %s, want empty 204", removed.Code, removed.Body.String())
				}
				requireDeletedBy(t, rig.database, visible.ID, "session", brokerTestSession)
				if events := documentMarkEvents(t, rig.database, "artifact.removed", visible.ID); len(events) != 1 {
					t.Fatalf("admitted delete recorded %d removal events, want 1", len(events))
				}
				restored := rig.serve(caller.presenting(t, http.MethodPost, path+visible.ID+"/restores", "document-writer", nil))
				if restored.Code != http.StatusOK {
					t.Fatalf("admitted agent restore = %d %s, want 200", restored.Code, restored.Body.String())
				}
				answer := decodeBody[model.Artifact](t, restored)
				if answer.ID != visible.ID || answer.DeletedAt != nil || answer.DeletedBy != nil || len(answer.Versions) == 0 {
					t.Fatalf("restore lost its live row or retained versions: %s", restored.Body.String())
				}
				requireLive(t, rig.database, visible.ID)
				var deletes int64
				if err := rig.database.Pool.QueryRow(t.Context(), `select delete_count from artifact_deletions where artifact_id = $1`, visible.ID).Scan(&deletes); err != nil || deletes != 1 {
					t.Fatalf("restore count = %d, %v, want retained 1", deletes, err)
				}
				if got := documentRowCounts(t, rig.database, visible.ID, visible.RefKey); !maps.Equal(got, kept) {
					t.Fatalf("delete/restore changed retained data: before=%v after=%v", kept, got)
				}
				if events := documentMarkEvents(t, rig.database, "artifact.restored", visible.ID); len(events) != 1 {
					t.Fatalf("admitted restore recorded %d restoration events, want 1", len(events))
				}
				var graphState string
				if err := rig.database.Pool.QueryRow(t.Context(), `select state from graph_nodes where kind = 'artifact' and id = $1`, visible.RefKey).Scan(&graphState); err != nil || graphState != "live" {
					t.Fatalf("retained document graph state = %q, %v, want live", graphState, err)
				}
			})
		}
	}
}

func TestDeletedByFollowsSessionSightBothVersions(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	owner := "/api/v1/issues/" + w.issue
	var documents []model.Artifact
	for _, kind := range []string{"session", "act"} {
		document := uploadDocument(t, w.handler, owner, "deleted-by-"+kind+".md", "# Deleted\n\nThe retained text.\n").Artifact
		if kind == "session" {
			wantStatus(t, "the titled session's delete", w.bearer(t, "agent-token", http.MethodDelete, "/api/v1/artifacts/"+document.ID,
				map[string]any{"actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusNoContent)
		} else {
			token := personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson)
			wantStatus(t, "the person's delete through T", w.bearer(t, token, http.MethodDelete, "/api/v1/artifacts/"+document.ID+"?session="+sightHidden, nil), http.StatusNoContent)
		}
		documents = append(documents, document)
	}
	read := func(login, version, id string) *httptest.ResponseRecorder {
		return dispatchRequest(t, w.handler, http.MethodGet, "/api/"+version+"/artifacts/"+id, nil, login)
	}
	for _, document := range documents {
		for _, version := range []string{"v1", "v2"} {
			alice, bob := read(rlsOwner, version, document.ID), read(rlsMember, version, document.ID)
			if alice.Code != http.StatusGone || bob.Code != http.StatusGone || bob.Body.String() != alice.Body.String() {
				t.Fatalf("all-public deleted mark differs: alice=%d %s bob=%d %s", alice.Code, alice.Body.String(), bob.Code, bob.Body.String())
			}
		}
	}
	w.hush(t)
	for _, document := range documents {
		_, stored := deletedMark(t, w.database, document.ID)
		if stored == nil {
			t.Fatal("deleted_by has no stored actor to mask")
		}
		switch stored.Kind {
		case "session":
			if stored.ID != sightHidden || stored.Origin == nil || stored.Origin.SessionTitle != sightHiddenTitle {
				t.Fatalf("deleted_by has no stored session origin to mask: %+v", stored)
			}
		case "user":
			if stored.ID != rlsOwner || stored.Origin != nil || !stored.Proven || stored.Act == nil ||
				stored.Act.Session != sightHidden || stored.Act.SessionProven || stored.Act.TokenID == "" ||
				stored.Act.TokenName != "probe" || !slices.Equal(stored.Act.Scopes, []string{model.ScopePerson}) {
				t.Fatalf("deleted_by is not the person's token act without a session origin: %+v", stored)
			}
		default:
			t.Fatalf("deleted_by kind = %q, want session or user", stored.Kind)
		}
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+"/"+document.Name, func(t *testing.T) {
				for _, login := range []string{rlsMember, rlsOwner} {
					response := read(login, version, document.ID)
					if response.Code != http.StatusGone {
						t.Fatalf("deleted public document = %d %s, want 410", response.Code, response.Body.String())
					}
					var body struct {
						DeletedBy json.RawMessage `json:"deleted_by"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if stored.Kind == "session" {
						if login == rlsOwner {
							requireWholeActor(t, "alice's deleted_by", body.DeletedBy, *stored)
						} else {
							requireBareActor(t, "bob's deleted_by", body.DeletedBy, sightHidden)
						}
					} else {
						want := *stored
						if login == rlsMember {
							want.Act = &model.ActorAct{Session: sightHidden}
						}
						encoded, err := json.Marshal(want)
						if err != nil {
							t.Fatal(err)
						}
						if !sameJSON(body.DeletedBy, encoded) {
							t.Errorf("%s's deleted_by = %s, want the complete actor %s", login, body.DeletedBy, encoded)
						}
					}
					list := dispatchRequest(t, w.handler, http.MethodGet, "/api/"+version+"/issues/"+w.issue+"/artifacts?include_deleted=true", nil, login)
					if list.Code != http.StatusOK {
						t.Fatalf("deleted list = %d %s", list.Code, list.Body.String())
					}
					var value any
					if err := json.Unmarshal(list.Body.Bytes(), &value); err != nil {
						t.Fatal(err)
					}
					path := "$[].deleted_by"
					if version == "v2" {
						path = "$.items[].deleted_by"
					}
					actors := objectsAt(value, path)
					if len(actors) != 2 {
						t.Fatalf("deleted list has %d deleted_by actors, want both: %s", len(actors), list.Body.String())
					}
					if login == rlsMember && strings.Contains(list.Body.String(), sightHiddenTitle) {
						t.Fatalf("bob's deleted list disclosed the hidden deleter's title: %s", list.Body.String())
					}
				}
			})
		}
		if _, after := deletedMark(t, w.database, document.ID); after == nil || after.Origin != nil && after.Origin.SessionTitle != sightHiddenTitle {
			t.Fatalf("delivery masking changed the stored deleter: %+v", after)
		}
	}
}
