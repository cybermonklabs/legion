//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("access", accessTourSteps) }

func accessTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	projectMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(path map[string]string, body any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			values := map[string]string{"key": tour.Project(t)}
			for name, value := range path {
				values[name] = value
			}
			return testserver.TourRequest{Path: values, Body: body, As: alice}
		}
	}
	const listed = "listed@example.com"
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				const owner = "owner@example.com"
				testserver.SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), owner, "full", "")
				return onProject(nil, map[string]any{"visibility": model.ProjectPublic, "owner": owner})(t, tour)
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/projects/{key}/access/persons/{email}", Status: http.StatusOK,
			Setup: onProject(map[string]string{"email": listed}, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/members", Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				testserver.SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), "member@example.com", "restricted", "")
				return testserver.TourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
			Missing: []testserver.TourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"person": {listed}}, As: testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourAccessAccount))}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/membership", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Project(t)}, Query: url.Values{"person": {listed}},
					As: testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourAccessAccount)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					As:   testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.PrivacyTestStoreSubject)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				key := tour.Project(t)
				fixture := testserver.AccessFixture{Database: tour.Database}
				testserver.SeedPrivacyPreparation(t, fixture, key, "preparing", 1)
				t.Cleanup(func() { testserver.SeedPrivacyPreparation(t, fixture, key, "cancelled", 2) })
				return testserver.TourRequest{
					Path: map[string]string{"key": key, "store": "archive"},
					Body: map[string]any{"revision": 1, "held": "held"},
					As:   testserver.TourBearer(tour.ServiceTokens.MintAs(t, apitest.PrivacyTestStoreSubject)),
				}
			},
			Missing: []testserver.TourMissing{
				{Param: "key", Value: "NOPE", Code: apicode.PrivacyRevisionStale},
				{Param: "store", Value: "unlisted", Code: apicode.PrivacyStoreRequired},
			},
		},
	}
}
