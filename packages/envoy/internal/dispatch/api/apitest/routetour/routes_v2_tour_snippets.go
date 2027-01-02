//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("snippets", snippetsTourSteps) }

func snippetsTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	return []testserver.TourStep{
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a repository no project names",
			Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path:  map[string]string{"owner": "tour", "repo": "named-by-no-project"},
					Query: url.Values{"blob": {"main/main.go"}, "from": {"1"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				owner, repo := tour.SnippetRepository(t, "package main\n\nfunc main() {}\n")
				return testserver.TourRequest{
					Path:  map[string]string{"owner": owner, "repo": repo},
					Query: url.Values{"blob": {apitest.ShaOne + "/main.go"}, "from": {"1"}, "to": {"3"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: apitest.TourSealedStep + " grants it",
			Status: http.StatusOK, Setup: readSealed(apitest.TourGitHubGranted),
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: apitest.TourSealedStep + " refuses it",
			Status: http.StatusOK, Setup: readSealed(apitest.TourGitHubRefused),
		},
		{
			Method: http.MethodGet, Pattern: "/snippets", Name: "a repository no project names",
			Status: http.StatusOK,
			Setup: func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Query: url.Values{"repo": {"tour/named-by-no-project"}, "blob": {"main/main.go"}, "from": {"1"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/snippets", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				owner, repo := tour.SnippetRepository(t, "package main\n\nfunc main() {}\n")
				return testserver.TourRequest{
					Query: url.Values{"repo": {owner + "/" + repo}, "blob": {apitest.ShaOne + "/main.go"}, "from": {"1"}, "to": {"3"}},
					As:    alice,
				}
			},
		},
	}
}

func readSealed(login string) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
		tour.SealedRepository(t)
		tour.LinkGitHubReader(t, login)
		owner, repo, _ := strings.Cut(apitest.TourSealedRepository, "/")
		return testserver.TourRequest{
			Path:  map[string]string{"owner": owner, "repo": repo},
			Query: url.Values{"blob": {apitest.TourSealedCommit + "/" + apitest.TourSealedPath}, "from": {"1"}, "to": {"2"}},
			As:    testserver.TourPerson(login),
		}
	}
}
