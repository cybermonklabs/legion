//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("node-operations", nodeOperationsTourSteps) }

func nodeOperationsTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}/node-operations", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			sent := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				map[string]any{"body": "Every write keeps its order."}, "alice")
			if sent.Code != http.StatusCreated {
				t.Fatalf("seed the requirement's source for the tour: %d %s", sent.Code, sent.Body.String())
			}
			source := "dispatch://" + issue.Key + "/message/" + apitest.DecodeBody[model.Message](t, sent).ID
			return TourRequest{
				Path: map[string]string{"key": issue.Key},
				Body: map[string]any{"ops": []map[string]any{
					{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source},
					{"op": "state", "node": source, "state": graphstore.StateOvertaken},
				}},
				As: TourPerson("alice"),
			}
		},
		Missing: []TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}},
	}}
}
