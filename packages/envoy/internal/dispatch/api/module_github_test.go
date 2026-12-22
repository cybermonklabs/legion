package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-github holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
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
	// The drive project's default repository is driveRepo, so the caller sees a project that names
	// it: on every request the handler reads whether one does (projectsNameRepositoryQuery), and
	// the first request reads the file at the link's commit through driveGitHub, which the process
	// keeps for every later one. P at a browser reads it once more under P's linked GitHub account,
	// whose expired token the read refreshes (expiredLink).
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {
		target:      "/api/v1/repositories/" + driveRepo + "/snippet?blob=" + shaOne + "/" + driveSnippetPath + "&from=1&to=2",
		statement:   statementOf(`\bfrom\s+projects\s+p\s+where\s+p\.key\s*=\s*any\(\$1::text\[\]\)\s+and\s+p\.default_repo\s*=\s*\$2::text\b`),
		expiredLink: true,
	},
	// Every credential this row's drive sends is a token, which names no verified browser
	// principal, so the route refuses it before it reads anything of the account.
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

var _ = AddTestHookNames([]string{
	"POST /api/v1/github/_test/age",
	"GET /api/v1/github/_test/authority",
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	// Settings' Disconnect GitHub, which ends the signed-in person's own GitHub account link and
	// revokes the access token it holds. goingToolRoutes gives it no row on purpose: only that
	// person ends their own link, and the loop that proposes operations on Dispatch's graph must
	// never propose that. Keep it here; never give it a row.
	"DELETE /api/v1/me/github-account",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "a GitHub App private key",

	// Served at both versions by one row; every caller of the probe is a header identity.
	"GET /api/v1/me/github-account": "a verified browser principal, which a header identity never names",
	"GET /api/v2/me/github-account": "a verified browser principal, which a header identity never names",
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

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	// Reads projects and issues (projectsNameRepositoryQuery), the snippet authority and cache rows (store.GitHubSnippets) and GitHub; no artifact or version.
	{route: "GET /api/v1/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
	{route: "GET /api/v2/me/github-account", class: noVersion, handler: "(*server).getGitHubAccount"},
	{route: "GET /api/v2/repositories/{owner}/{repo}/app-installation", class: noVersion, handler: "(*server).getAppInstallation"},
	// Reads projects and issues (projectsNameRepositoryQuery), the snippet authority and cache rows (store.GitHubSnippets) and GitHub; no artifact or version.
	{route: "GET /api/v2/repositories/{owner}/{repo}/snippet", class: noVersion, handler: "(*server).getGitHubSnippet"},
})

var _ = AddTourSteps("github-account", githubAccountTourSteps)

// githubAccountTourSteps are the route tour's steps of the GitHub account status: a verified
// browser principal that linked no account, answered unlinked. The refusals of a caller with no
// verified principal are held where a real sign-in runs (cmd/dispatch's principal rows).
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

// projectsGitHubTourSteps is the route tour's step of a repository's app installation.
func projectsGitHubTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			// GitHub answers 404 for a repository it does not show the App, which is {installed:
			// false} and no 404 of Dispatch's (ruling A), so the step names no missing object.
			Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/app-installation", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"owner": "tour", "repo": "not-installed"}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("snippets", snippetsTourSteps)

// snippetsTourSteps are the route tour's steps of the GitHub snippet route: a repository no project
// names, answered with no lines and no GitHub read, and a project's default repository at a commit,
// answered with its lines. Neither names a missing object: the first step is the route's answer to
// a repository no project names, 200 with no snippet and no 404 of Dispatch's, which tells no
// reader which repositories projects name (github_snippet.go, namesAStoredObject).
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
