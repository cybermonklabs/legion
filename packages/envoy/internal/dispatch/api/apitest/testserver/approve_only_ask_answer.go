//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func OpenApproveOnlyAsks(t *testing.T, rig *ApproveOnlyRig, version ApproveOnlyVersion) apitest.ApproveOnlyAsks {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, rig.Handler, version.Project, "Asks under the approve-only token", "A document to approve.\n")
	opened := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "A plain question for the person?",
		"options":  []map[string]any{{"label": "Yes"}, {"label": "No"}},
		"actor":    apitest.SessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the question = %d %s; want 201", opened.Code, opened.Body.String())
	}
	question := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened)
	requested := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"summary": "Approve this document?", "actor": apitest.SessionActor(),
	})
	if requested.Code != http.StatusCreated {
		t.Fatalf("open the approval request = %d %s; want 201", requested.Code, requested.Body.String())
	}
	approval := apitest.DecodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if question.ID == "" || approval == "" {
		t.Fatalf("the issue's asks are question %q and approval request %q: %s %s", question.ID, approval, opened.Body.String(), requested.Body.String())
	}
	return apitest.ApproveOnlyAsks{Question: question.ID, Approval: approval, Document: issue.PrimaryArtifactID}
}

func (version ApproveOnlyVersion) Answering(t *testing.T, rig *ApproveOnlyRig, token, ask string, selected []string, text string) *http.Request {
	t.Helper()
	body := map[string]any{"selected": selected, "expected_edited_at": nil}
	if text != "" {
		body["text"] = text
	}
	if version.Prefix == ApproveV1.Prefix {
		return rig.Caller.Presenting(t, http.MethodPost, version.Prefix+"/asks/"+ask+"/answer", token, body)
	}
	body["state"] = "answered"
	return rig.Caller.Presenting(t, http.MethodPut, version.Prefix+"/asks/"+ask+"/state", token, body)
}
