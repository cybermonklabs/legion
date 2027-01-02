//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("role-holders", roleHoldersTourSteps) }

func roleHoldersTourSteps() []testserver.TourStep {
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: testserver.TourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.RoleHolderPublication(tour.Issue(t), testserver.TourHolders)
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.PublishRoleHolders(t, issue, testserver.TourHolders)
				return testserver.RoleHolderPublication(issue, apitest.ReversedTour(testserver.TourHolders))
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, As: testserver.TourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.RoleHolderPublication(issue, testserver.TourSessionHolders(issue))
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				holders := testserver.TourSessionHolders(issue)
				tour.PublishRoleHolderSessionSet(t, issue, holders)
				return testserver.RoleHolderPublication(issue, apitest.ReversedTour(holders))
			},
			Missing: issueMissing,
		},
	}
}
