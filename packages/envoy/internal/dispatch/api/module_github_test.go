package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = moduleRoutes("dispatch-github",
	"DELETE /api/v1/me/github-account",
	"DELETE /api/v2/me/github-account",
	"GET /api/v1/github/_test/authority",
	"GET /api/v1/me/github-account",
	"GET /api/v1/repositories/{owner}/{repo}/snippet",
	"GET /api/v2/_test/github/authority",
	"GET /api/v2/me/github-account",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation",
	"GET /api/v2/repositories/{owner}/{repo}/snippet",
	"POST /api/v1/github/_test/age",
	"POST /api/v2/_test/github/age",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {
		target:      "/api/v1/repositories/" + driveRepo + "/snippet?blob=" + shaOne + "/" + driveSnippetPath + "&from=1&to=2",
		statement:   statementOf(`\bfrom\s+projects\s+p\s+where\s+p\.key\s*=\s*any\(\$1::text\[\]\)\s+and\s+p\.default_repo\s*=\s*\$2::text\b`),
		expiredLink: true,
	},
	"GET /api/v1/me/github-account": {target: "/api/v1/me/github-account", status: http.StatusForbidden,
		fromMemory: "a token names no verified browser principal, so the route refuses it 403 BROWSER_SIGN_IN_REQUIRED having read no account"},
	"GET /api/v1/github/_test/authority": {
		target:    "/api/v1/github/_test/authority?kind=generation&repository=acme/widgets",
		statement: statementOf(`\bfrom\s+github_repository_generations\s+where\s+repository\b`),
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/me/github-account":                            {from: "GET /api/v1/me/github-account"},
	"GET /api/v2/repositories/{owner}/{repo}/snippet":          {from: "GET /api/v1/repositories/{owner}/{repo}/snippet"},
	"GET /api/v2/_test/github/authority":                       {from: "GET /api/v1/github/_test/authority", target: "/api/v2/_test/github/authority?kind=generation&repository=acme/widgets"},
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {from: "GET /api/v1/github/app-installation/{owner}/{repo}", target: "/api/v2/repositories/acme/widgets/app-installation"},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/github/_test/age": noObject,
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "a GitHub App private key",
	"GET /api/v1/me/github-account":                            "a verified browser principal, which a header identity never names",
	"GET /api/v2/me/github-account":                            "a verified browser principal, which a header identity never names",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
})

var _ = AddSightBlindExempt(map[string]string{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
})

var _ = AddSightWalkSeeds(map[string]sightWalkSeed{
	"GET /api/v2/repositories/{owner}/{repo}/snippet": seedHiddenSnippet,
})

var _ = AddTourSteps("github-account", githubAccountTourSteps)

func githubAccountTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourVerifiedPerson()}
		},
	}, {
		Method: http.MethodDelete, Pattern: "/me/github-account", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourVerifiedPerson()}
		},
	}}
}

var _ = AddTourSteps("projects-github", projectsGitHubTourSteps)

func projectsGitHubTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/app-installation", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"owner": "tour", "repo": "not-installed"}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("snippets", snippetsTourSteps)

func snippetsTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a repository no project names",
			Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{
					Path:  map[string]string{"owner": "tour", "repo": "named-by-no-project"},
					Query: url.Values{"blob": {"main/main.go"}, "from": {"1"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Name: "a project's default repository",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				owner, repo := tour.snippetRepository(t, "package main\n\nfunc main() {}\n")
				return tourRequest{
					Path:  map[string]string{"owner": owner, "repo": repo},
					Query: url.Values{"blob": {shaOne + "/main.go"}, "from": {"1"}, "to": {"3"}},
					As:    alice,
				}
			},
		},
	}
}
