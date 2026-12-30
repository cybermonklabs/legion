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

// TourCheckedInComment is a new comment of the tour's issue whose thread alice turned a check-in on
// for.
func TourCheckedInComment(t *testing.T, tour *RouteTour) string {
	t.Helper()
	comment := tour.Comment(t, tour.Issue(t))
	response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/comments/"+comment+"/check-in",
		map[string]any{"session_id": apitest.TourRecipient}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("turn on a check-in on comment %s: status=%d body=%s", comment, response.Code, response.Body.String())
	}
	return comment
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
	comment := func(t *testing.T, tour *RouteTour) string { return tour.Comment(t, tour.Issue(t)) }
	checkedInIssue := func(t *testing.T, tour *RouteTour) string {
		TourCheckedInComment(t, tour)
		return tour.Issue(t).Key
	}
	return []TourStep{
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/check-in", Status: http.StatusCreated,
			Setup: on("id", comment, map[string]any{"session_id": apitest.TourRecipient}), Missing: commentMissing,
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
