//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

// askBlockIssue creates another issue of the TEST project whose spec is markdown, forced past
// the duplicate check, and answers its key and the id of its spec. createInteractionIssue makes
// the project it is given, so a test that already created one issue of TEST takes this instead.
func AskBlockIssue(t *testing.T, handler http.Handler, title, markdown string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	response := CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": markdown, "force": true,
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}
