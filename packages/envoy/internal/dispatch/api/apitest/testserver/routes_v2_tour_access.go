//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/rolefront"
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
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				const owner = "owner@example.com"
				SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), owner, "full", "")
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPut, Pattern: "/members/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), "member@example.com", "restricted", "")
				return TourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: alice}
			},
			Missing: []TourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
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
		{
			Method: http.MethodPut, Pattern: "/groups", Internal: true, Status: http.StatusOK,
			RefusesUndeclared: true, UndeclaredCode: apicode.GroupsBody,
			SetupIsolated: func(t *testing.T, register RegisterServer) (*RouteTour, TourRequest) {
				front, err := rolefront.Enforce("access-dispatch-{role}@example.com", "wp-")
				if err != nil {
					t.Fatal(err)
				}
				issuer := apitest.NewServiceTokenIssuer(t)
				handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{
					Register: register, TestHooks: apitest.RouteTourTestHooks, Oidc: issuer.Verifier(t), RoleFront: front,
				})
				roles := http.Header{}
				roles.Set(rolefront.Header, "access-dispatch-group-set@example.com")
				tour := &RouteTour{Handler: handler, Database: database, Served: served, register: register, Routes: tourRouteIndex(served), ServiceTokens: issuer}
				return tour, TourRequest{
					Body: map[string]any{"as_of": time.Now().UTC().Add(-time.Minute),
						"groups": map[string][]string{"access-dispatch-admin@example.com": {"alice@example.com"}}},
					As:     TourBearer(issuer.MintAs(t, "system:serviceaccount:role-front:group-feed")),
					Header: roles,
				}
			},
		},
	}
}
