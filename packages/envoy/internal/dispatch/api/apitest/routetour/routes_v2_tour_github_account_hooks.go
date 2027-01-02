//go:build testhooks

package routetour

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

func githubAccountTourSteps() []testserver.TourStep {
	return []testserver.TourStep{{
		Method: http.MethodGet, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			if signedIn := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/me", nil, apitest.TourPrincipalLogin); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", apitest.TourPrincipalLogin, signedIn.Code, signedIn.Body.String())
			}
			return testserver.TourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Name: "a linked account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			if signedIn := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/me", nil, apitest.TourGitHubGranted); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", apitest.TourGitHubGranted, signedIn.Code, signedIn.Body.String())
			}
			tour.LinkGitHubReader(t, apitest.TourGitHubGranted)
			tour.Github.Answer(http.MethodDelete, "/applications/"+apitest.TourOAuthClient+"/token", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			return testserver.TourRequest{As: testserver.TourPerson(apitest.TourGitHubGranted)}
		},
	}}
}

func tourVerifiedPerson() testserver.TourCaller {
	return testserver.TourPerson(apitest.TourPrincipalLogin)
}
