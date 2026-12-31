//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (r *BrokerTokenRig) AsPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
}

func SeedProject(t *testing.T, rig *BrokerTokenRig, key, name string) apitest.ProjectFixture {
	t.Helper()
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": name})
	if created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": key, "title": name + " work", "spec": "# Spec\n\nA passage.",
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create an issue in %s: status=%d body=%s", key, issue.Code, issue.Body.String())
	}
	fixture := apitest.ProjectFixture{Key: key, Issue: apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key}

	document := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nA project document.",
	})
	if document.Code != http.StatusCreated {
		t.Fatalf("upload a project document to %s: status=%d body=%s", key, document.Code, document.Body.String())
	}
	fixture.Document = apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, document).Artifact.ID
	if fixture.Document == "" {
		t.Fatalf("the uploaded project document has no id: %s", document.Body.String())
	}

	fixture.Ask = SeededID(t, rig, "ask", "/api/v1/issues/"+fixture.Issue+"/asks", map[string]any{
		"question": "Which way for " + key + "?",
	})
	fixture.Comment = SeededID(t, rig, "comment", "/api/v1/issues/"+fixture.Issue+"/comments", map[string]any{
		"body": "A remark on " + key + ".",
	})
	fixture.Message = SeededID(t, rig, "message", "/api/v1/issues/"+fixture.Issue+"/messages", map[string]any{
		"body": "A note on " + key + ".",
	})
	return fixture
}

func SeededID(t *testing.T, rig *BrokerTokenRig, kind, path string, body any) string {
	t.Helper()
	response := rig.AsPerson(t, http.MethodPost, path, body)
	if response.Code != http.StatusCreated {
		t.Fatalf("seed a %s at %s: status=%d body=%s", kind, path, response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
	if id == "" {
		t.Fatalf("the seeded %s has no id: %s", kind, response.Body.String())
	}
	return id
}

// retraction admits (refuseRetractionBy), so a retraction by a token proving that session is the
func SeedCheckResult(t *testing.T, rig *BrokerTokenRig, fixture apitest.ProjectFixture) apitest.ProjectFixture {
	t.Helper()
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+fixture.Issue, "verification.md", apitest.TwoChecks)
	fixture.Result = apitest.RecordResultAsSession(t, rig.Handler, fixture.Issue, apitest.BrokerTestSession,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)).ID
	return fixture
}
