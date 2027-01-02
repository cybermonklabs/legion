//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() { addTourSteps("role-failures", roleFailuresTourSteps) }

func roleFailuresTourSteps() []TourStep {
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return RoleFailureRecord(tour.Issue(t), TourRoleFailure())
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Internal: true, Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return RoleFailureRecord(tour.Issue(t), TourRoleFailure())
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Name: "a failure the issue holds",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := RoleFailureRecord(tour.Issue(t), TourRoleFailure())
				route := tour.StepRoute(t, TourStep{Method: http.MethodPost, Pattern: "/issues/{key}/role-failures"})
				if recorded := tour.Send(t, route, request, ""); recorded.Code != http.StatusCreated {
					t.Fatalf("record an agent failure of %s: %d %s", request.Path["key"], recorded.Code, recorded.Body.String())
				}
				return request
			},
			Missing: issueMissing,
		},
	}
}

// TourRoleFailure is a failure of an agent as the issue's Legion daemon sends it, less the daemon's
// actor.
func TourRoleFailure() map[string]any {
	return map[string]any{
		"kind": "start_failed", "role": "implementer", "task": "default", "cause": "launch_refused",
		"detail": "the provider refused the launch", "launch": 1, "at": "2026-12-01T10:00:00Z",
	}
}

// RoleFailureRecord is the request of the issue's Legion daemon that records failure on issue.
func RoleFailureRecord(issue apitest.TourIssue, failure map[string]any) TourRequest {
	body := map[string]any{"actor": map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)}}
	maps.Copy(body, failure)
	return TourRequest{Path: map[string]string{"key": issue.Key}, Body: body, As: TourBearer("agent-token")}
}
