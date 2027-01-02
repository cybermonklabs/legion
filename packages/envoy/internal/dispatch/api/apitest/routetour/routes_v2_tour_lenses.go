//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func init() { addTourSteps("lenses", lensesTourSteps) }

func lensesTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-9", Code: apicode.IssueNotFound}}
	return []testserver.TourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/lenses", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.TourRequest{
					Path: map[string]string{"key": issue.Key},
					Body: map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "botec"},
					As:   alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "on a node", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				if created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec"}, "alice"); created.Code != http.StatusCreated {
					t.Fatalf("seed a lens for the tour: %d %s", created.Code, created.Body.String())
				}
				return testserver.TourRequest{Query: url.Values{"on": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lenses", Name: "whole chain of a lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				spec := "dispatch://" + issue.Key + "/spec"
				first := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "trade-off"}, "alice")
				if first.Code != http.StatusCreated {
					t.Fatalf("seed the first lens of the chain: %d %s", first.Code, first.Body.String())
				}
				firstLens := apitest.DecodeBody[issues.LensInvokedForTest](t, first)
				second := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/lenses",
					map[string]any{"on": spec, "kind": "botec", "triggered_by": firstLens.Address}, "alice")
				if second.Code != http.StatusCreated {
					t.Fatalf("seed the second lens of the chain: %d %s", second.Code, second.Body.String())
				}
				secondLens := apitest.DecodeBody[issues.LensInvokedForTest](t, second)
				return testserver.TourRequest{Query: url.Values{"chain": {secondLens.Address}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/lens-kinds", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} },
		},
	}
}
