//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("people", peopleTourSteps) }

func peopleTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/people", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/people/{email}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), "member@example.com", "full", "")
				return TourRequest{Path: map[string]string{"email": "member@example.com"}, Body: map[string]any{"registration": "full"}, As: alice}
			},
			Missing: []TourMissing{{Param: "email", Value: "nobody@example.com", Code: apicode.MemberNotFound}},
		},
	}
}
