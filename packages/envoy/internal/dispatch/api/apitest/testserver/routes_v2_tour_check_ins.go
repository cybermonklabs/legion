//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("check-ins", checkInsTourSteps) }

// tourKnownRecipient makes apitest.TourRecipient a session Dispatch knows, which a check-in must
// name: alice's direct message to it is such a record.
func tourKnownRecipient(t *testing.T, tour *RouteTour) {
	t.Helper()
	sent := apitest.PostAgentMessage(t, tour.Handler, apitest.TourRecipient, map[string]any{"body": "Report on the tour here.", "delivery": "btw"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("message %s: status=%d body=%s", apitest.TourRecipient, sent.Code, sent.Body.String())
	}
}

// TourCheckInComment is a new comment of the tour's issue whose thread can take a check-in for
// apitest.TourRecipient.
func TourCheckInComment(t *testing.T, tour *RouteTour) string {
	t.Helper()
	tourKnownRecipient(t, tour)
	return tour.Comment(t, tour.Issue(t))
}

// TourCheckedInComment is a new comment of the tour's issue whose thread alice turned a check-in on
// for.
func TourCheckedInComment(t *testing.T, tour *RouteTour) string {
	t.Helper()
	_, comment := tourCheckedIn(t, tour)
	return comment
}

// tourCheckedIn turns a check-in on for a new comment of a new issue and gives both, since each
// tour.Issue call makes another issue.
func tourCheckedIn(t *testing.T, tour *RouteTour) (apitest.TourIssue, string) {
	t.Helper()
	tourKnownRecipient(t, tour)
	issue := tour.Issue(t)
	comment := tour.Comment(t, issue)
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/comments/"+comment+"/check-in",
		map[string]any{"session_id": apitest.TourRecipient}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("turn on a check-in on comment %s: status=%d body=%s", comment, response.Code, response.Body.String())
	}
	return issue, comment
}

func checkInsTourSteps() []TourStep {
	alice := TourPerson("alice")
	commentMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.CommentNotFound}}
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	on := func(param string, object func(*testing.T, *RouteTour) string, body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{param: object(t, tour)}, Body: body, As: alice}
		}
	}
	checkedInIssue := func(t *testing.T, tour *RouteTour) string {
		issue, _ := tourCheckedIn(t, tour)
		return issue.Key
	}
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/check-in", Status: http.StatusCreated,
			Setup: on("id", TourCheckInComment, map[string]any{"session_id": apitest.TourRecipient}), Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/check-in", Name: "a pause", Status: http.StatusOK,
			Setup: on("id", TourCheckedInComment, map[string]any{"state": "paused"}), Missing: commentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/comments/{id}/check-in", Status: http.StatusOK,
			Setup: on("id", TourCheckedInComment, nil), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/check-in", Status: http.StatusOK,
			Setup: on("id", TourCheckedInComment, nil), Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/check-in-settings", Status: http.StatusOK,
			Setup:   on("key", checkedInIssue, map[string]any{"prompt": "Say what merged, with links.", "interval_hours": 4}),
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/check-ins", Status: http.StatusOK,
			Setup: on("key", checkedInIssue, nil), Missing: issueMissing,
		},
	}
}
