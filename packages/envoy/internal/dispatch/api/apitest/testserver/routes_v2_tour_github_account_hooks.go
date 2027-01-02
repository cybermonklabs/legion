//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("github-account", githubAccountTourSteps) }

func githubAccountTourSteps() []TourStep {
	ends := func(change TourStep) []TourStep {
		patch := change
		patch.Method, patch.Pattern = http.MethodPatch, "/me"
		patch.RefusesUndeclared, patch.UndeclaredCode = true, apicode.InvalidInput
		patch.Setup = func(t *testing.T, tour *RouteTour) TourRequest {
			request := change.Setup(t, tour)
			request.Body = map[string]any{"github_account": nil}
			return request
		}
		return []TourStep{change, patch}
	}
	steps := []TourStep{{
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
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Name: "a linked account", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			if signedIn := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/me", nil, apitest.TourGitHubGranted); signedIn.Code != http.StatusOK {
				t.Fatalf("sign %s in: %d %s", apitest.TourGitHubGranted, signedIn.Code, signedIn.Body.String())
			}
			tour.linkGitHubReader(t, apitest.TourGitHubGranted)
			tour.Github.Answer(http.MethodDelete, "/applications/"+apitest.TourOAuthClient+"/token", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			return TourRequest{As: TourPerson(apitest.TourGitHubGranted)}
		},
	}}
	return slices.Concat(steps[:1], ends(steps[1]), ends(steps[2]))
}

func tourVerifiedPerson() TourCaller { return TourPerson(apitest.TourPrincipalLogin) }
