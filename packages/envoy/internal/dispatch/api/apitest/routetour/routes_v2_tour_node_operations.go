//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("node-operations", nodeOperationsTourSteps) }

func nodeOperationsTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/node-operations", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			sent := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				map[string]any{"body": "Every write keeps its order."}, "alice")
			if sent.Code != http.StatusCreated {
				t.Fatalf("seed the requirement's source for the tour: %d %s", sent.Code, sent.Body.String())
			}
			return testserver.TourRequest{
				Path: map[string]string{"key": issue.Key},
				Body: map[string]any{"ops": []map[string]any{{
					"op": "create", "kind": "requirement", "text": "Writes keep their order.",
					"under": "dispatch://" + issue.Key + "/message/" + apitest.DecodeBody[model.Message](t, sent).ID,
				}}},
				As: testserver.TourPerson("alice"),
			}
		},
		Missing: []testserver.TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
	}}
}
