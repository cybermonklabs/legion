package github

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{LeftOut: "it ends a credential: the person's own link to a GitHub account"},

		Method: http.MethodDelete, Pattern: "/me/github-account", Caller: routing.Caller{Kind: routing.CallerBrowser}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, OnRequestPool: true,
		OwnerRules: []ownerrule.Rule{dispatchgithub.OwnerEndsOwnConnection, dispatchgithub.OwnerEndsReaderProofs},
		Description: "Disconnect the GitHub account of the caller's verified browser principal. " +
			"Ends that connection generation, clears its sealed tokens and deletes its reader proofs. " +
			"Another principal's connection is unchanged. An already unlinked account stays unchanged. " +
			"Answers the new account status, with no token. Requires a same-origin browser request. " +
			"A signed-in person without a verified browser principal, and every machine credential, " +
			"are refused 403 BROWSER_SIGN_IN_REQUIRED, as GET /me/github-account refuses them.",
		Handler:  (&Server{Server: s}).disconnectGitHubAccount,
		Resource: "github-account", Kind: routing.KindSingleton,
		Scope:    routing.ScopeSession,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: gitHubAccountStatus{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, browserPrincipalMissingRefusal},
	}
})
