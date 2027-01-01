//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ApprovalCorrectionFixture struct {
	Handler http.Handler
	Issue   string
	Ask     model.Ask
	Path    string
	Body    map[string]any
}

func ClosedApprovalForCorrection(t *testing.T, handler http.Handler, both bool) ApprovalCorrectionFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "VER", "Correct a closed approval", "A spec\n")
	return closedApprovalForIssue(t, handler, issue.Key, issue.PrimaryArtifactID, both)
}

func closedApprovalForIssue(t *testing.T, handler http.Handler, issueKey, artifactID string, both bool) ApprovalCorrectionFixture {
	t.Helper()
	if both {
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issueKey, "verification.md", "# Verification\n\nOne.\n")
	}
	requested := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor(), "include_verification": both})
	apitest.RequireTaken(t, "open approval request", requested, http.StatusCreated)
	request := apitest.DecodeBody[apitest.ApprovalRequestAsk](t, requested)
	want := 1
	if both {
		want = 2
	}
	if request.Ask == nil || len(request.Ask.Approval.Documents) != want {
		t.Fatalf("approval request = %+v, want %d documents", request, want)
	}
	ask := apitest.AnswerAskForChange(t, handler, request.Ask.ID, "alice", "Approve", nil)
	if ask.Answer == nil {
		t.Fatal("approval has no answer")
	}
	documents := make([]map[string]any, 0, want)
	for _, document := range request.Ask.Approval.Documents {
		reviews := apitest.ListReviews(t, handler, document.ArtifactID)
		if len(reviews) != 1 || reviews[0].AskID == nil || *reviews[0].AskID != ask.ID || reviews[0].Version != document.Version {
			t.Fatalf("reviews for %s = %+v, want one review of the answered request and version", document.ArtifactID, reviews)
		}
		documents = append(documents, map[string]any{
			"artifact_id": document.ArtifactID, "version": document.Version, "expected_review_id": reviews[0].ID,
		})
	}
	return ApprovalCorrectionFixture{
		Handler: handler, Issue: issueKey, Ask: ask, Path: "/api/v2/asks/" + ask.ID + "/approval-review-corrections",
		Body: map[string]any{
			"expected_answer_at": ask.Answer.At, "expected_edited_at": ask.EditedAt, "documents": documents,
			"state": "changes_requested", "reason": "Please clarify the condition.", "actor": apitest.SessionActor(),
		},
	}
}
