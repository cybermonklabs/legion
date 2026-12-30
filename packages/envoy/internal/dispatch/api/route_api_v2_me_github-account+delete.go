package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/me/github-account", Caller: callerRule{Kind: callerBrowser},
		Sight: sightOwn,
		Description: "Disconnect the GitHub account of the caller's verified browser principal. " +
			"Ends that connection generation, clears its sealed tokens and deletes its reader proofs. " +
			"Another principal's connection is unchanged. An already unlinked account stays unchanged. " +
			"Answers the new account status, with no token. Requires a same-origin browser request. " +
			"A signed-in person without a verified browser principal, and every machine credential, " +
			"are refused 403 BROWSER_SIGN_IN_REQUIRED, as GET /me/github-account refuses them.",
		Handler:     s.disconnectGitHubAccount,
		GoingExempt: "only the signed-in person ends their own GitHub account link",
		Resource:    "github-account", Kind: kindSingleton,
		Scope:       scopeSession,
		Shape:       routeShape{Status: http.StatusOK, Response: gitHubAccountStatus{}},
		Refusals:    []apicode.Refusal{undeclaredKeyRefusal, browserPrincipalMissingRefusal},
		RefusalForm: RefusalProblem,
	}
})
