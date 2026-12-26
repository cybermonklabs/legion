package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAConversationFilesNewPostsDoNotInheritItsLatestWritersProject(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	// The limited writer's session is theirs alone only where its history is complete.
	storetest.CompleteSessionHistory(t, rig.database)
	const writerPerson = "writer@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	seedExec(t, rig.database, "the writer's upload session", `insert into agent_sessions (id, person) values ($1, $2)`, agentSession, writerPerson)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private file writer", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writerPerson)
	requireTaken(t, "mint the file writer", minted, http.StatusCreated)
	writer := decodeBody[agentTokenResponse](t, minted).Token
	const privateFile = "Private project file content."
	body, contentType, err := apitest.MultipartUpload(map[string]string{
		"name": "private-file.txt", "actor": `{"kind":"session","id":"` + agentSession + `"}`,
	}, "private-file.txt", "text/plain", []byte(privateFile))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+agentSession+"/artifacts", body)
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("Authorization", "Bearer "+writer)
	uploaded := rig.serve(request)
	requireTaken(t, "upload a private writer's conversation file", uploaded, http.StatusCreated)
	file := decodeBody[artifactUploadResponse](t, uploaded)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, source := range []struct{ kind, field string }{{"comments", "body"}, {"asks", "question"}} {
		words := "A new public conversation " + source.kind + "."
		created := rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/"+source.kind, map[string]any{source.field: words})
		id := createdID(t, created)
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/" + source.kind + "/" + id
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "the file member reads the new post", inside, http.StatusOK)
			outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
			requireTaken(t, "a full member reads the post's own public words", outside, http.StatusOK)
			if !strings.Contains(outside.Body.String(), words) || strings.Contains(outside.Body.String(), privateFile) {
				t.Errorf("post read inherited or disclosed its file's text: %s", outside.Body)
			}
		}
		if source.kind == "asks" {
			moved := handAskOn(t, rig.handler, id, "bob", brokerTestPerson)
			if moved.AskedOf == nil || *moved.AskedOf != "bob" || moved.WaitingOnPerson != "bob" {
				t.Fatalf("handing on a projectless conversation question lost its recipient: %+v", moved)
			}
		}
	}
	for _, version := range []string{"v1", "v2"} {
		outside := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/artifacts/"+file.Artifact.ID, nil, "bob")
		requireTaken(t, "the file itself stays private", outside, http.StatusNotFound)
	}
}
