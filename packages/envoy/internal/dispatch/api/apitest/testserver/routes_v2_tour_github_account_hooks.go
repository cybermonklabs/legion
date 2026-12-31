//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

func githubAccountTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *RouteTour) TourRequest {
			return TourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			if signedIn := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/me", nil, apitest.TourPrincipalLogin); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", apitest.TourPrincipalLogin, signedIn.Code, signedIn.Body.String())
			}
			return TourRequest{As: tourVerifiedPerson()}
		},
	}}
}

func tourVerifiedPerson() TourCaller { return TourPerson(apitest.TourPrincipalLogin) }
