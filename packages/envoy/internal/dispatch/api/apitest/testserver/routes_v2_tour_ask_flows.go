//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (tour *RouteTour) Edit(t *testing.T, issue apitest.TourIssue, op map[string]any) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/artifacts/"+issue.Document+"/edits",
		tour.EditBody(t, issue, op), http.StatusOK)
	AwaitSettled(t, tour.Database, issue.Document)
}

func (tour *RouteTour) EditBody(t *testing.T, issue apitest.TourIssue, op map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"ops": []map[string]any{op}}
	if op["op"] == "delete" {
		body["precondition"] = map[string]any{"document": apitest.ReadDocumentPrecondition(t, tour.Handler, issue.Document).Token}
	}
	return body
}

func (tour *RouteTour) Answer(t *testing.T, ask, text string) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
		map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}, http.StatusOK)
}

func (tour *RouteTour) QuestionBlock(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.Edit(t, issue, map[string]any{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock})
	id, _, _ := strings.Cut(strings.TrimPrefix(apitest.TourQuestionBlock, ":::ask{#"), "}")
	return apitest.OutsideAskOfBlock(t, apitest.OutsideAsksOf(t, tour.Handler, issue.Key, "all"), id).ID
}

func (tour *RouteTour) ApprovalRequest(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	return apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, apitest.OutsideSession(apitest.TourSession).Must(t, tour.Handler, http.MethodPost,
		apitest.ApprovalRequestsAt("v2", issue.Document), map[string]any{"summary": "The tour's spec as it stands."}, http.StatusCreated)).Ask.ID
}
