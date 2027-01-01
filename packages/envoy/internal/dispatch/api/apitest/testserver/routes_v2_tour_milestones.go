//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("milestones", milestoneTourSteps) }

func milestoneTourSteps() []TourStep {
	const collection = "/issues/{key}/milestones"
	const item = collection + "/{id}"
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	itemMissing := append(append([]TourMissing{}, issueMissing...), TourMissing{Param: "id", Value: "missing-milestone", Code: apicode.MilestoneNotFound})
	setup := func(t *testing.T, tour *RouteTour) TourRequest {
		return TourRequest{Path: map[string]string{"key": tour.Issue(t).Key, "id": "first-eval"}, As: TourPerson("alice")}
	}
	seed := func(t *testing.T, tour *RouteTour) TourRequest {
		req := setup(t, tour)
		route := tour.RequireMounted(t, http.MethodPut, item)
		req.Body = map[string]any{"name": "First evaluation"}
		apitest.WantStatus(t, "store a milestone", tour.Send(t, route, req, ""), http.StatusOK)
		req.Body = nil
		return req
	}
	return []TourStep{
		{Method: http.MethodGet, Pattern: collection, Status: http.StatusOK, Setup: setup, Missing: issueMissing},
		{Method: http.MethodGet, Pattern: item, Status: http.StatusOK, Setup: seed, Missing: itemMissing},
		{Method: http.MethodPut, Pattern: item, Status: http.StatusOK, Missing: issueMissing,
			RefusesUndeclared: true, UndeclaredCode: apicode.MilestoneInput, Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				req := setup(t, tour)
				req.Body = map[string]any{"name": "First evaluation"}
				return req
			}},
		{Method: http.MethodDelete, Pattern: item, Status: http.StatusOK, Setup: seed, Missing: itemMissing},
	}
}
