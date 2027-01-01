package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github/ownerrules"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DisconnectAccount ends the link of the caller's verified browser principal to a GitHub account.
var DisconnectAccount = routing.Declare(Operations, routing.Operation[AccountInput, AccountOutput]{
	Huma: huma.Operation{Method: http.MethodDelete, Path: "/me/github-account", Description: "Disconnect the GitHub account of the caller's verified browser principal. " +
		"Ends that connection generation, clears its sealed tokens and deletes its reader proofs. " +
		"Another principal's connection is unchanged. An already unlinked account stays unchanged. " +
		"Answers the new account status, with no token. Requires a same-origin browser request. " +
		"A signed-in person without a verified browser principal, and every machine credential, " +
		"are refused 403 BROWSER_SIGN_IN_REQUIRED, as GET /me/github-account refuses them."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerBrowser}, Versions: routing.OnlyV2,
		Sight:       routing.SightOwn,
		OwnerRules:  []ownerrule.Rule{ownerrules.OwnerEndsReaderProofs},
		GoingExempt: "only the signed-in person ends their own GitHub account link",
		Resource:    "github-account", Kind: routing.KindSingleton,
		Scope:    routing.ScopeSession,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, browserPrincipalMissingRefusal},
	},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: wire.GitHubAccountStatus{}},
})
