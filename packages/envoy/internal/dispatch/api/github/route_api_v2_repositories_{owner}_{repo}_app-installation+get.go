package github

import (
	"net/http"

	githubwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/app-installation", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/repositories/{owner}/{repo}"},
		Sight:    routing.SightOpenOnly,
		Read:     s.DeclaredRead("GET /api/v1/github/app-installation/{owner}/{repo}"),
		Description: "Whether Dispatch's GitHub App, which GitHub sends the repository's webhook events through, is " +
			"installed on the repository, read from GitHub on every call: installed, false when GitHub answers 404, " +
			"for a repository no mapping names too. 400 INVALID_REPOSITORY, before GitHub is asked anything, when " +
			"the path's owner or name has a character GitHub does not allow or the name is . or .. or empty or longer " +
			"than 100 characters (a trailing .git trimmed). 503 GITHUB_APP_UNCONFIGURED when Dispatch holds no App " +
			"key, 502 GITHUB_UNREADABLE naming the repository and none of GitHub's words on any other failure.",
		Handler:  (&Server{Server: s}).getAppInstallation,
		Resource: "app-installation", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: githubwire.AppInstallationResponse{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal, core.GitHubAppKeyMissingRefusal, core.GitHubReadFailedRefusal},
	}
})
