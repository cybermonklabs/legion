//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("status-writes", statusWritesTourSteps) }

func statusWritesTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/status-writes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			return TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"status": "todo", "expected_sequence": apitest.ReadMarkedIssueState(t, tour.Database, issue.Key).LastSeq,
				"write_id": uuid.NewString(),
			}, As: TourPerson("alice")}
		},
		Missing: []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
