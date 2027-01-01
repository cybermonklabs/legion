package github

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	// AccountInput is the input of both operations of the linked account.
	AccountInput = routing.In[nothing, nothing]
	// AccountOutput is the linked account after either operation.
	AccountOutput struct {
		Body wire.GitHubAccountStatus
	}
)

// GetAccount reads the GitHub account of the caller's verified browser principal.
var GetAccount = routing.Declare(Operations, routing.Operation[AccountInput, AccountOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/me/github-account", Description: "The GitHub account linked to the caller's verified browser principal: the immutable account " +
		"(the sign-in issuer and its subject) that the browser's verified sign-in, or Identity-Aware Proxy's " +
		"verified assertion, names, never an email, a header or a token's owner. state is connected, " +
		"reconnect_required or unlinked; github_user_id is the linked account's numeric GitHub id as a decimal " +
		"string and github_login its login, both null while unlinked; connection_generation is the link's " +
		"generation, which an unlink, a relink and a revocation advance, \"0\" where the principal never linked " +
		"one. No token is ever answered. A credential that is no verified browser sign-in, a personal or " +
		"broker-issued token or the shared token among them, and a signed-in person whose browser holds no " +
		"verified principal (a session from before principals, or one a later sign-in of the address replaced) " +
		"are 403 BROWSER_SIGN_IN_REQUIRED: sign in again to link."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerBrowser}, Sight: routing.SightOwn, Read: readNoHistory,
		Resource: "github-account", Kind: routing.KindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, browserPrincipalMissingRefusal},
	},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: wire.GitHubAccountStatus{}},
})
