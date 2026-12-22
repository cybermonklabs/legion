package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/credential"
)

func TestIssueStatusUsesAControllerGrantForSynchronousDispatch(t *testing.T) {
	h, _, statuses := newArchitectHarness(t, nil, nil)
	grant := controllerGrant(t, h)
	recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
		GrantID: grant.GrantID, Issue: "LEGION-208", Status: "todo", ExpectedSequence: 7,
	}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("issue status = %d: %s", recorder.Code, recorder.Body)
	}
	var response IssueStatusResponse
	decodeInto(t, recorder, &response)
	if len(statuses.writes) != 1 || statuses.writes[0] != (statusWrite{issue: "LEGION-208", status: "todo", seq: 7}) {
		t.Fatalf("Dispatch writes = %#v", statuses.writes)
	}
}

func TestIssueStatusReportsAnExpiredControllerGrant(t *testing.T) {
	now := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	h, _, _ := newArchitectHarness(t, credential.New(func() time.Time { return now }), nil)
	grant := controllerGrant(t, h)
	now = now.Add(time.Minute)
	refused(t, h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
		GrantID: grant.GrantID, Issue: "LEGION-208", Status: "todo", ExpectedSequence: 7,
	}, nil), http.StatusForbidden, "GRANT_EXPIRED")
}

// TestIssueStatusRefusesBacklogAndWritesNothing: Dispatch takes a move to backlog only from a
// person or the project's controller under its own credential, and the daemon writes as itself,
// so set_status refuses backlog before it reads or writes Dispatch, and its refusal tells the
// controller to make the move in Dispatch.
func TestIssueStatusRefusesBacklogAndWritesNothing(t *testing.T) {
	h, _, statuses := newArchitectHarness(t, nil, nil)
	grant := controllerGrant(t, h)
	recorder := h.request(http.MethodPost, "/legion/v1/issues/status", IssueStatusRequest{
		GrantID: grant.GrantID, Issue: "LEGION-208", Status: "backlog", ExpectedSequence: 7,
	}, nil)
	// refused decodes the answer and so drains the recorder's body; it answers the sentence.
	if sentence := refused(t, recorder, http.StatusBadRequest, "INVALID_STATUS"); !strings.Contains(sentence, "dispatch issue-update --issue LEGION-208 --status backlog") {
		t.Errorf("the refusal %q does not tell the controller to move the issue in Dispatch itself", sentence)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %#v, want none", statuses.writes)
	}
}
