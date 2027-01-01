package github

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/github-account", Caller: routing.Caller{Kind: routing.CallerBrowser},
		Sight: routing.SightOwn,
		Read:  core.ReadNoHistory,
		Description: "The GitHub account linked to the caller's verified browser principal: the immutable account " +
			"(the sign-in issuer and its subject) that the browser's verified sign-in, or Identity-Aware Proxy's " +
			"verified assertion, names, never an email, a header or a token's owner. state is connected, " +
			"reconnect_required or unlinked; github_user_id is the linked account's numeric GitHub id as a decimal " +
			"string and github_login its login, both null while unlinked; connection_generation is the link's " +
			"generation, which an unlink, a relink and a revocation advance, \"0\" where the principal never linked " +
			"one. No token is ever answered. A credential that is no verified browser sign-in, a personal or " +
			"broker-issued token or the shared token among them, and a signed-in person whose browser holds no " +
			"verified principal (a session from before principals, or one a later sign-in of the address replaced) " +
			"are 403 BROWSER_SIGN_IN_REQUIRED: sign in again to link.",
		Handler:  (&Server{Server: s}).getGitHubAccount,
		Resource: "github-account", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: gitHubAccountStatus{}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, browserPrincipalMissingRefusal},
	}
})
