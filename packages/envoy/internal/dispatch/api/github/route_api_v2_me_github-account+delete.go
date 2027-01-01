package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/github-account", Caller: core.CallerRule{Kind: core.CallerBrowserForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOwnForAPI,
		OwnerRules: []store.OwnerRule{dispatchgithub.OwnerEndsReaderProofs},
		Description: "Disconnect the GitHub account of the caller's verified browser principal. " +
			"Ends that connection generation, clears its sealed tokens and deletes its reader proofs. " +
			"Another principal's connection is unchanged. An already unlinked account stays unchanged. " +
			"Answers the new account status, with no token. Requires a same-origin browser request. " +
			"A signed-in person without a verified browser principal, and every machine credential, " +
			"are refused 403 BROWSER_SIGN_IN_REQUIRED, as GET /me/github-account refuses them.",
		Handler:     (&Server{Server: s}).disconnectGitHubAccount,
		GoingExempt: "only the signed-in person ends their own GitHub account link",
		Resource:    "github-account", Kind: core.KindSingletonForAPI,
		Scope:    core.ScopeSessionForAPI,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: gitHubAccountStatus{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, browserPrincipalMissingRefusal},
	}
})
