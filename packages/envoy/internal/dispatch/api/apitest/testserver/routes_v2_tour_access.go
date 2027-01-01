//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("access", accessTourSteps) }

func accessTourSteps() []TourStep {
	alice := TourPerson("alice")
	projectMissing := []TourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	onProject := func(path map[string]string, body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			values := map[string]string{"key": tour.Project(t)}
			for name, value := range path {
				values[name] = value
			}
			return TourRequest{Path: values, Body: body, As: alice}
		}
	}
	const listed = "listed@example.com"
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, nil), Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/access", Status: http.StatusOK,
			Setup: onProject(nil, map[string]any{"visibility": model.ProjectPublic}), Missing: projectMissing,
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), "member@example.com", "full", "")
				return TourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/people/{email}", Name: "a registration of a full member", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"email": "registrant@example.com"},
					Body: map[string]any{"registration": map[string]any{"member_kind": "full"}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/people/{email}", Name: "the removal of a registration", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				const registered = "registered@example.com"
				response := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/people/"+registered,
					map[string]any{"registration": map[string]any{"member_kind": "full"}}, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("register the email: %d %s", response.Code, response.Body.String())
				}
				return TourRequest{Path: map[string]string{"email": registered}, Body: map[string]any{"registration": nil}, As: alice}
			},
			Missing: []TourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
		{
			Method: http.MethodPatch, Pattern: "/people/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.Project(t)
				response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/projects/"+key+"/access/persons/"+listed, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("list the invited email: %d %s", response.Code, response.Body.String())
				}
				return TourRequest{As: alice, Path: map[string]string{"email": listed}, Body: map[string]any{"passkey_link": map[string]any{}}}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/access/person", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"person": {listed}}, As: TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourAccessAccount))}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/membership", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)}, Query: url.Values{"person": {listed}},
					As: TourBearer(tour.ServiceTokens.MintAs(t, apitest.TourAccessAccount)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/privacy-state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"key": tour.Project(t)},
					As:   TourBearer(tour.ServiceTokens.MintAs(t, apitest.PrivacyTestStoreSubject)),
				}
			},
			Missing: projectMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/projects/{key}/privacy-state/acks/{store}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				key := tour.Project(t)
				fixture := AccessFixture{Database: tour.Database}
				SeedPrivacyPreparation(t, fixture, key, "preparing", 1)
				t.Cleanup(func() { SeedPrivacyPreparation(t, fixture, key, "cancelled", 2) })
				return TourRequest{
					Path: map[string]string{"key": key, "store": "archive"},
					Body: map[string]any{"revision": 1, "held": "held"},
					As:   TourBearer(tour.ServiceTokens.MintAs(t, apitest.PrivacyTestStoreSubject)),
				}
			},
			Missing: []TourMissing{
				{Param: "key", Value: "NOPE", Code: apicode.PrivacyRevisionStale},
				{Param: "store", Value: "unlisted", Code: apicode.PrivacyStoreRequired},
			},
		},
	}
}
