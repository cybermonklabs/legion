//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *PrivateProjectRig) SweepMake(t *testing.T, project, kind string) []string {
	t.Helper()
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	record := func(what, issue string) string {
		t.Helper()
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", apitest.ResultBody("k1", "pass", apitest.NewHeadCommit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	fileIssue := func() string {
		t.Helper()
		return rig.Issue(t, project, "A sweep issue", map[string]any{"spec": "# Spec"})
	}
	projectDocument := func() model.Artifact {
		t.Helper()
		return CreateProjectDocument(t, rig.Handler, project, fmt.Sprintf("Design notes %d", apitest.SweepCounter.Add(1)), "# Design notes\n")
	}
	switch kind {
	case "issues":
		return []string{fileIssue()}
	case "projects":
		return []string{project}
	case "artifacts":
		issue := fileIssue()
		issueDoc := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nOne.\n").Artifact
		return []string{projectDocument().ID, issueDoc.ID}
	case "asks":
		issue, projectDoc := fileIssue(), projectDocument()
		anchor := map[string]string{"artifact": projectDoc.Slug, "quote": "Design"}
		return []string{
			created("ask on the issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which?"})),
			created("ask on the document", rig.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+projectDoc.ID+"/asks", map[string]any{"question": "Ready?", "anchor": anchor})),
		}
	case "comments":
		issue, projectDoc := fileIssue(), projectDocument()
		anchor := map[string]string{"artifact": projectDoc.Slug, "quote": "Design"}
		return []string{
			created("comment on the issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})),
			created("comment on the document", rig.AsPerson(t, http.MethodPost, "/api/v1/artifacts/"+projectDoc.ID+"/comments", map[string]any{"body": "Use Plan.", "anchor": anchor})),
		}
	case "messages":
		issue := fileIssue()
		return []string{created("message on the issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A note."}))}
	case "results":
		issue := fileIssue()
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
		holder := rig.Issue(t, apitest.BrokerTestProject, "A holder of a check", map[string]any{"spec": "# Spec"})
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+holder, "verification.md", apitest.TwoChecks)
		below := rig.Issue(t, project, "An issue that records on the holder's check", map[string]any{"parent": holder})
		return []string{record("result on the issue", issue), record("result against a check of another project", below)}
	}
	t.Fatalf("the walk files no object of kind %q", kind)
	return nil
}

// SweepSend sends to the address where the route is served so the walk reaches its access policy.
func (rig *PrivateProjectRig) SweepSend(t *testing.T, token string, table []core.ApiRouteForTest, route core.ApiRouteForTest, path string) apitest.SweepAnswer {
	t.Helper()
	body := map[string]any{}
	switch route.Method + " " + route.Pattern {
	case "PUT /api/v2/issues/{key}/claim-plan":
		body = TourClaimPlanBody()
	case "PUT /api/v2/issues/{key}/claim-steps/{task}/state":
		body["action"] = "start"
	}
	asked := AtPublicAddress(t, table, route, path, body)
	response := rig.Send(t, token, asked.Method, asked.Target, asked.Body)
	code := ""
	if response.Code >= http.StatusBadRequest {
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			code = apitest.SweepNotJSON
		} else {
			code = body.Code
		}
	}
	return apitest.SweepAnswer{Status: response.Code, Code: code}
}
