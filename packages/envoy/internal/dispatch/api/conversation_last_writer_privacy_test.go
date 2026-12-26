package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestConversationPostEditsUseTheLastWritingCredential(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	const writerPerson = "writer@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	file := uploadConversationFile(t, rig, writerPerson, "last-writer.txt", "A conversation file.")
	const original = "The original public conversation wording."
	const private = "Private project replacement wording."
	const current = "The latest public conversation wording."
	comment := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{"body": original}, writerPerson))
	ask := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/asks", map[string]any{"question": original + "?"}, writerPerson))
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private replacement writer", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writerPerson)
	requireTaken(t, "mint the replacement writer", minted, http.StatusCreated)
	writer := decodeBody[agentTokenResponse](t, minted).Token
	for _, post := range []struct{ kind, id, field string }{{"comments", comment, "body"}, {"asks", ask, "question"}} {
		body := map[string]any{post.field: private}
		if post.kind == "asks" {
			body["actor"] = map[string]string{"kind": "session", "id": "replacement-writer"}
		}
		replaced := agentRequest(t, rig.handler, http.MethodPatch, "/api/v1/"+post.kind+"/"+post.id, body, writer)
		requireTaken(t, "replace the post under the private credential", replaced, http.StatusOK)
	}
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, post := range []struct{ kind, id, field string }{{"comments", comment, "body"}, {"asks", ask, "question"}} {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/" + post.kind + "/" + post.id
			inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, writerPerson)
			requireTaken(t, "member reads the replacement", inside, http.StatusOK)
			if !strings.Contains(inside.Body.String(), private) {
				t.Fatalf("replacement lacks its current text: %s", inside.Body)
			}
			hidden := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
			if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), private) {
				t.Errorf("outsider reads private replacement: %d %s", hidden.Code, hidden.Body)
			}
		}
		replaced := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/"+post.kind+"/"+post.id, map[string]any{post.field: current}, writerPerson)
		requireTaken(t, "replace the post under the public credential", replaced, http.StatusOK)
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/" + post.kind + "/" + post.id
			outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
			requireTaken(t, "outsider reads only the public replacement", outside, http.StatusOK)
			if !strings.Contains(outside.Body.String(), current) || strings.Contains(outside.Body.String(), private) {
				t.Errorf("public replacement read mixes source versions: %s", outside.Body)
			}
		}
	}
	for _, path := range []string{"/api/v1/comments/" + comment + "/history", "/api/v2/comments/" + comment + "/corrections"} {
		inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, writerPerson)
		requireTaken(t, "member reads the copied replacement history", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), private) {
			t.Fatalf("member history lacks the private replacement: %s", inside.Body)
		}
		outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		requireTaken(t, "outsider reads the public history", outside, http.StatusOK)
		if !strings.Contains(outside.Body.String(), original) || strings.Contains(outside.Body.String(), private) {
			t.Errorf("history moved copied private words with the current post: %s", outside.Body)
		}
	}
}
