//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("status-writes", statusWritesTourSteps) }

func statusWritesTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/status-writes", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Body: map[string]any{
				"status": "todo", "expected_sequence": apitest.ReadMarkedIssueState(t, tour.Database, issue.Key).LastSeq,
				"write_id": uuid.NewString(),
			}, As: testserver.TourPerson("alice")}
		},
		Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}
