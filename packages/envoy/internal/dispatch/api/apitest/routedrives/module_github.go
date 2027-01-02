//go:build testhooks

package routedrives

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {
		Target:      "/api/v1/repositories/$githubOwner/$githubRepo/snippet?blob=" + apitest.ShaOne + "/" + apitest.DriveSnippetPath + "&from=1&to=2",
		Statement:   apitest.StatementOf(`\bfrom\s+projects\s+p\s+where\s+p\.key\s*=\s*any\(\$1::text\[\]\)\s+and\s+p\.default_repo\s*=\s*\$2::text\b`),
		ExpiredLink: true,
	},
	"GET /api/v1/me/github-account": {Target: "/api/v1/me/github-account", Status: http.StatusForbidden,
		FromMemory: "a token names no verified browser principal, so the route refuses it 403 BROWSER_SIGN_IN_REQUIRED having read no account"},
	"GET /api/v1/github/_test/authority": {
		Target:    "/api/v1/github/_test/authority?kind=generation&repository=$githubOwner/$githubRepo",
		Statement: apitest.StatementOf(`\bfrom\s+github_repository_generations\s+where\s+repository\b`),
	},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/me/github-account":                            {From: "GET /api/v1/me/github-account"},
	"GET /api/v2/repositories/{owner}/{repo}/snippet":          {From: "GET /api/v1/repositories/{owner}/{repo}/snippet"},
	"GET /api/v2/snippets":                                     {From: "GET /api/v1/repositories/{owner}/{repo}/snippet", Target: "/api/v2/snippets?repo=$githubOwner/$githubRepo&blob=" + apitest.ShaOne + "/" + apitest.DriveSnippetPath + "&from=1&to=2"},
	"GET /api/v2/_test/github/authority":                       {From: "GET /api/v1/github/_test/authority", Target: "/api/v2/_test/github/authority?kind=generation&repository=acme/widgets"},
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {From: "GET /api/v1/github/app-installation/{owner}/{repo}", Target: "/api/v2/repositories/acme/widgets/app-installation"},
	"GET /api/internal/repositories/{owner}/{repo}":            {From: "GET /api/v1/github/app-installation/{owner}/{repo}", Target: "/api/internal/repositories/acme/widgets"},
})
