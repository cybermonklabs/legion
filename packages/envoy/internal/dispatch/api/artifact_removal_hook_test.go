package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removeWithTheHook sends POST /api/v1/artifacts/{id}/_test/remove as alice, who made the artifact.
func removeWithTheHook(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/remove", nil, "alice")
}

// assertRemovedWhole fails unless the artifact went as a removal takes one: no artifact row and no
// row of the catalogue naming it (assertNoRowNamesTheDocument), one artifact.removed event on its
// issue carrying it, and its node stated gone under that event.
func assertRemovedWhole(t *testing.T, handler http.Handler, database *store.Store, issueKey string, artifact model.Artifact) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists(select 1 from artifacts where id = $1)`, artifact.ID).Scan(&held); err != nil {
		t.Fatalf("read the artifact row of %s: %v", artifact.Slug, err)
	}
	if held {
		t.Fatalf("the artifact row of %s is still there after the removal", artifact.Slug)
	}
	if read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID, nil, "alice"); read.Code != http.StatusNotFound ||
		decodeBody[refusedWrite](t, read).Code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the read of the removed %s: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", artifact.Slug, read.Code, read.Body.String())
	}
	assertNoRowNamesTheDocument(t, database, artifact.ID)

	removals := 0
	for _, event := range issueEvents(t, handler, issueKey) {
		if event.Type != "artifact.removed" {
			continue
		}
		var payload removedEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the artifact.removed payload %s: %v", event.Payload, err)
		}
		if payload.Artifact.ID == artifact.ID {
			removals++
		}
	}
	if removals != 1 {
		t.Fatalf("%s holds %d artifact.removed events of %s, want one", issueKey, removals, artifact.Slug)
	}
	requireDocumentNode(t, database, artifact.RefKey, graphstore.StateGone, artifactEvent(t, database, "artifact.removed", artifact.ID))
}

// The test hook POST /api/v1/artifacts/{id}/_test/remove runs DELETE's removal without its
// untouched tests, for what a browser test uploads in every run of a timed act. A document that
// holds written versions and a picture, which DELETE refuses, each go whole: 204 and no body, no
// artifact row and no row of the catalogue naming it, artifact.removed on the issue, and the
// artifact's node stated gone under that event. The removal's own refusals still hold - the
// issue's spec, a project's document and an artifact of an agent's conversation - and without
// DISPATCH_TEST_HOOKS the route is not mounted: 404, and the artifact stays.
func TestTheRemovalHookRemovesAWrittenDocumentAndAPictureWhole(t *testing.T) {
	t.Parallel()
	// The settlement is held back past the run (pastTheRun), so the written document's second
	// version is the one this test settles, and no settlement of the server's own runs beside it.
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, settle: pastTheRun})
	spec := createInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("a document with a written version goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A document a test wrote in")
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Written notes", "# Notes\n\nA passage.\n").Artifact
		// The document is written in and settled: a second version holding words, and the
		// stored updates it settled.
		if _, err := replaceDocumentText(database, deps.Docs, document.ID, "# Notes\n\nA passage, written again.\n", alice); err != nil {
			t.Fatalf("write in the document: %v", err)
		}
		if version, err := settleDocumentVersion(database, deps.Docs, document.ID, alice); err != nil || !version.Wrote {
			t.Fatalf("settle the written document = %#v (%v), want a version written", version, err)
		}
		if versions := readDocument(t, handler, document.ID).Versions; len(versions) != 2 {
			t.Fatalf("the written document holds %d versions, want 2", len(versions))
		}
		assertRemovalRefused(t, handler, "the written document", document,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(document, "it holds writing"))

		if response := removeWithTheHook(t, handler, document.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the written document: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, document)
	})

	t.Run("an uploaded picture goes whole", func(t *testing.T) {
		issue := titleIssue(t, handler, "A picture a test uploaded")
		picture := uploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
		assertRemovalRefused(t, handler, "the picture", picture,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(picture, "it is a "+picture.Kind+" and not a document"))

		if response := removeWithTheHook(t, handler, picture.ID); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("the hook's removal of the picture: status=%d body=%s, want 204 and no body", response.Code, response.Body.String())
		}
		assertRemovedWhole(t, handler, database, issue.Key, picture)
	})

	t.Run("what the removal cannot take is still refused", func(t *testing.T) {
		specDocument := readDocument(t, handler, spec.PrimaryArtifactID)
		project := createProjectDocument(t, handler, "TEST", "A project runbook", "# Runbook\n")
		uploaded := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", pngBytes("pixels"), "alice")
		if uploaded.Code != http.StatusCreated {
			t.Fatalf("upload to the agent's conversation: status=%d body=%s", uploaded.Code, uploaded.Body.String())
		}
		conversation := decodeBody[uploadedArtifact](t, uploaded).Artifact
		for _, refused := range []struct {
			what     string
			artifact model.Artifact
			status   int
			code     string
			sentence string
		}{
			{
				what: "the issue's spec", artifact: specDocument,
				status: http.StatusConflict, code: "ARTIFACT_NOT_UNTOUCHED",
				sentence: notUntouchedSentence(specDocument, "it is the issue's spec"),
			},
			{
				what: "a project's document", artifact: project,
				status: http.StatusBadRequest, code: "ARTIFACT_PROJECT_DOCUMENT",
				sentence: fmt.Sprintf("artifact %s (%s) belongs to project %s; a project's document is not removed",
					project.Slug, project.Name, project.Project),
			},
			{
				what: "an artifact of an agent's conversation", artifact: conversation,
				status: http.StatusBadRequest, code: "ARTIFACT_AGENT_OWNED",
				sentence: fmt.Sprintf("artifact %s (%s) belongs to agent %s's conversation; an artifact of a conversation is not removed",
					conversation.Slug, conversation.Name, agentSession),
			},
		} {
			response := removeWithTheHook(t, handler, refused.artifact.ID)
			refusal := decodeBody[refusedWrite](t, response)
			if response.Code != refused.status || refusal.Code != refused.code || refusal.Error != refused.sentence {
				t.Errorf("the hook's removal of %s: status=%d body=%s, want %d %s %q",
					refused.what, response.Code, response.Body.String(), refused.status, refused.code, refused.sentence)
			}
			var held bool
			if err := database.Pool.QueryRow(context.Background(),
				`select exists(select 1 from artifacts where id = $1)`, refused.artifact.ID).Scan(&held); err != nil || !held {
				t.Errorf("%s after the refusal: held %t (%v), want its row still there", refused.what, held, err)
			}
		}
	})

	t.Run("without the test hooks the route is not mounted", func(t *testing.T) {
		t.Parallel()
		bare, _, _ := newTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, bare, "TEST", "A server with no test hooks", "# Spec\n")
		picture := uploadImage(t, bare, issue.Key, "diagram.png", "pixels").Artifact
		if response := removeWithTheHook(t, bare, picture.ID); response.Code != http.StatusNotFound {
			t.Fatalf("the hook without DISPATCH_TEST_HOOKS: status=%d body=%s, want 404", response.Code, response.Body.String())
		}
		if held := readDocument(t, bare, picture.ID); held.ID != picture.ID {
			t.Fatalf("the picture after the unmounted hook = %#v, want %s", held, picture.ID)
		}
	})
}
