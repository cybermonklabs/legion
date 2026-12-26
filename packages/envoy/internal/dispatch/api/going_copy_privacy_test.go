package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingCopiedWordsKeepTheirSourceProjectAfterTheCommentChangesProject(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	const writerPerson = "writer@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	file := uploadConversationFile(t, rig, writerPerson, "notes.txt", "A conversation file.")
	requireTaken(t, "place the writing session in the public project", rig.send(t, scopedToken, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	writer := mintSessionWriter(t, rig, writerPerson, privateTestProject)
	session := model.Actor{Kind: "session", ID: brokerTestSession}
	const copied, current = "The copied launch title", "A public replacement"
	source := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{
		"body": copied, "actor": session,
	}, writer))
	requireStoredSessionComment(t, rig, source, privateTestProject, "")

	ctx := store.WithSystemWork(t.Context())
	question, err := rig.served.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "bob"}, brokerTestProject, "Explain the launch title")
	if err != nil {
		t.Fatal(err)
	}
	caller := model.BrowserActor("bob")
	answering := rig.served.requestContext(withRequestViewer(t.Context(), caller))
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil))
	hits, err := rig.served.goingSearchForRequest(origin, "", question.Author, caller, question.ID)(answering, "copied launch title")
	if err != nil || len(hits) != 1 || hits[0].Kind != "comment" || hits[0].ID != source || !strings.Contains(hits[0].Snippet, copied) {
		t.Fatalf("searched words = %+v, %v; want the real source comment", hits, err)
	}
	if _, err := rig.served.goingBodies(question.ID, caller)(answering, hits); err != nil {
		t.Fatal(err)
	}
	if _, err := appendGoingEvent(ctx, rig.database.Pool, question.ID, going.Text(hits[0].Snippet)); err != nil {
		t.Fatal(err)
	}
	if _, err := endGoingRun(ctx, rig.database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	requireSourceProjects := func(want ...string) {
		t.Helper()
		var projects []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select target_project_keys from going_request_sources
			where request_id=$1::uuid and kind='comment' and item_id=$2`, question.ID, source).Scan(&projects); err != nil || !slices.Equal(projects, want) {
			t.Fatalf("recorded source projects = %v, %v; want %v", projects, err, want)
		}
	}
	requireSourceProjects(privateTestProject)
	path := "/api/v2/going-requests/" + question.ID + "/stream"
	control := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
	requireTaken(t, "read the copied public words", control, http.StatusOK)
	if !strings.Contains(control.Body.String(), copied) {
		t.Fatalf("the stream did not return the copied words: %s", control.Body)
	}

	replaced := agentRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+source, map[string]any{"body": current, "actor": session}, "agent-token")
	requireTaken(t, "replace the source under the session's public project", replaced, http.StatusOK)
	requireStoredSessionComment(t, rig, source, brokerTestProject, "")
	requireSourceProjects(brokerTestProject, privateTestProject)
	rig.makePrivate(t)
	visible := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+source, nil, "bob")
	requireTaken(t, "read the source in its public project", visible, http.StatusOK)
	if !strings.Contains(visible.Body.String(), current) || strings.Contains(visible.Body.String(), copied) {
		t.Fatalf("the source's current read mixes its projects: %s", visible.Body)
	}
	hidden := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
	missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet, "/api/v2/going-requests/"+missingResult+"/stream", nil, "", ""), "bob"))
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("copied words after their source changed project = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	request := storetest.Request(t, rig.database)
	var count int
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{brokerTestProject}, Open: true}),
		`select count(*) from going_events where request_id=$1::uuid`, question.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("raw copied frames = %d, %v; want none", count, err)
	}
}
