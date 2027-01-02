//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (r *BrokerTokenRig) AsPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
}

// PersonSender sends as AsPerson does.
func (r *BrokerTokenRig) PersonSender(t *testing.T) apitest.Sender {
	return func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return r.AsPerson(t, method, path, body)
	}
}

func SeedProject(t *testing.T, rig *BrokerTokenRig, key, name string) apitest.ProjectFixture {
	t.Helper()
	return seedProjectWith(t, rig, key, name, func(string, string, string) string { return "" })
}

func seedProjectWith(t *testing.T, rig *BrokerTokenRig, key, name string, plant func(word, what, where string) string) apitest.ProjectFixture {
	t.Helper()
	created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": name + plant("planted39name", "the name of the project", "projects")})
	if created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
	issue := rig.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": key, "title": name + " work" + plant("planted20title", "the title of an issue, the parent of a visible one and the blocker of another", "HIDDEN's first issue"),
		"spec": "# Spec\n\nA passage." + plant("planted21spec", "the text of a spec", "HIDDEN's first issue, spec"),
	})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create an issue in %s: status=%d body=%s", key, issue.Code, issue.Body.String())
	}
	fixture := apitest.ProjectFixture{Key: key, Issue: apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key}

	document := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nA project document." + plant("planted22document", "the text of a project document's first version", "HIDDEN's notes.md, version 1"),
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
		"question": "Which way for " + key + "?" + plant("planted24question", "a question", "HIDDEN's first issue"),
	})
	fixture.Comment = SeededID(t, rig, "comment", "/api/v1/issues/"+fixture.Issue+"/comments", map[string]any{
		"body": "A remark on " + key + "." + plant("planted25comment", "a comment's first text, corrected later", "HIDDEN's first issue"),
	})
	fixture.Message = SeededID(t, rig, "message", "/api/v1/issues/"+fixture.Issue+"/messages", map[string]any{
		"body": "A note on " + key + "." + plant("planted27message", "a message's first text, corrected later", "HIDDEN's first issue"),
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
	return seedCheckResultWith(t, rig, fixture, func(string, string, string) string { return "" })
}

func seedCheckResultWith(t *testing.T, rig *BrokerTokenRig, fixture apitest.ProjectFixture, plant func(word, what, where string) string) apitest.ProjectFixture {
	t.Helper()
	const text = "The server records a result against a check."
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+fixture.Issue, "verification.md",
		strings.Replace(apitest.TwoChecks, text, text+plant("planted30check", "the text of a check", "HIDDEN's first issue, verification.md"), 1))
	fields := map[string]any{}
	if observed := plant("planted31observed", "what a check's result observed", "HIDDEN's first issue, the result of k1"); observed != "" {
		fields["observed"] = "Seen in the run." + observed
	}
	fixture.Result = apitest.RecordResultAsSession(t, rig.Handler, fixture.Issue, apitest.BrokerTestSession,
		apitest.ResultBody("k1", "pass", apitest.HeadCommit, fields)).ID
	return fixture
}
