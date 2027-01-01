//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
)

func init() { addTourSteps("snippets", snippetsTourSteps) }

func snippetsTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a repository no project names",
			Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{
					Path:  map[string]string{"owner": "tour", "repo": "named-by-no-project"},
					Query: url.Values{"blob": {"main/main.go"}, "from": {"1"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				owner, repo := tour.snippetRepository(t, "package main\n\nfunc main() {}\n")
				return TourRequest{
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
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"repo": {"tour/named-by-no-project"}, "blob": {"main/main.go"}, "from": {"1"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/snippets", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				owner, repo := tour.snippetRepository(t, "package main\n\nfunc main() {}\n")
				return TourRequest{
					Query: url.Values{"repo": {owner + "/" + repo}, "blob": {apitest.ShaOne + "/main.go"}, "from": {"1"}, "to": {"3"}},
					As:    alice,
				}
			},
		},
	}
}

func readSealed(login string) func(*testing.T, *RouteTour) TourRequest {
	return func(t *testing.T, tour *RouteTour) TourRequest {
		tour.sealedRepository(t)
		tour.linkGitHubReader(t, login)
		owner, repo, _ := strings.Cut(apitest.TourSealedRepository, "/")
		return TourRequest{
			Path:  map[string]string{"owner": owner, "repo": repo},
			Query: url.Values{"blob": {apitest.TourSealedCommit + "/" + apitest.TourSealedPath}, "from": {"1"}, "to": {"2"}},
			As:    TourPerson(login),
		}
	}
}

func (tour *RouteTour) sealedRepository(t *testing.T) {
	t.Helper()
	var named bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select exists (select from projects where default_repo = $1)`, apitest.TourSealedRepository).Scan(&named); err != nil {
		t.Fatalf("read which project names %s: %v", apitest.TourSealedRepository, err)
	}
	if !named {
		apitest.SeedExec(t, tour.Database, "the private repository's project", `update projects set default_repo = $2 where key = $1`,
			tour.Project(t), apitest.TourSealedRepository)
	}
	const installation = "ghs_tour"
	tour.Github.Answer(http.MethodGet, "/repos/"+apitest.TourSealedRepository+"/installation", apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{
		"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		apitest.TourGitHubJSON(t, http.StatusCreated, map[string]any{"token": installation, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.Github.AnswerQueries(apitest.TourSealedRepository, func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token != installation && token != apitest.TourGitHubReaders[apitest.TourGitHubGranted].Token {
			apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{
				"type": "NOT_FOUND", "path": []string{"repository"}, "message": "Could not resolve to a Repository with the name '" + apitest.TourSealedRepository + "'.",
			}}})(w, r)
			return
		}
		apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{
			"databaseId": int64(3131), "visibility": "PRIVATE", "c0": map[string]any{
				"oid": apitest.TourSealedCommit,
				"file": map[string]any{"object": map[string]any{
					"byteSize": len(apitest.TourSealedText), "isBinary": false, "isTruncated": false, "text": apitest.TourSealedText,
				}},
			},
		}}})(w, r)
	})
}

// linkGitHubReader links login's GitHub account, once for its server, with a token that outlives
// the run.
func (tour *RouteTour) linkGitHubReader(t *testing.T, login string) {
	t.Helper()
	reader := apitest.TourGitHubReaders[login]
	connections := dispatchgithub.NewConnections(tour.Database.Pool, apitest.TestSigningKey)
	if held, err := connections.Account(t.Context(), reader.Principal); err != nil {
		t.Fatalf("read the GitHub account of %s: %v", login, err)
	} else if held.State != dispatchgithub.Unlinked {
		return
	}
	githubtest.Link(t, connections, reader.Principal, reader.User, githuboauth.Tokens{AccessToken: reader.Token, AccessExpiresIn: apitest.PastTheRun})
}

func (tour *RouteTour) snippetRepository(t *testing.T, content string) (owner, repo string) {
	t.Helper()
	owner, repo = "tour", "snippet-"+uuid.NewString()[:8]
	full := owner + "/" + repo
	apitest.SeedExec(t, tour.Database, "the project's default repository", `update projects set default_repo = $2 where key = $1`,
		tour.Project(t), full)
	tour.Github.Answer(http.MethodGet, "/repos/"+full+"/installation", apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{
		"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read"},
	}))
	tour.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation),
		apitest.TourGitHubJSON(t, http.StatusCreated, map[string]any{"token": "ghs_tour", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}))
	tour.Github.AnswerQueries(full, apitest.TourGitHubJSON(t, http.StatusOK, map[string]any{
		"data": map[string]any{"repository": map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC", "c0": map[string]any{
			"oid": apitest.ShaOne,
			"file": map[string]any{"object": map[string]any{
				"byteSize": len(content), "isBinary": false, "isTruncated": false, "text": content,
			}},
		}}},
	}))
	return owner, repo
}
