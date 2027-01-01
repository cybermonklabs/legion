package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPatch,
	Pattern:    "/api/v1/me/agent-tokens/{id}",
	Caller:     routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:      routing.SightOwn,
	OwnerRules: []ownerrule.Rule{store.OwnerManagesPersonalTokens},
	Description: "Set the scopes of one of the caller's personal agent tokens {scopes}: the whole set it is to hold, with the mint's refusals, answering the updated token, which keeps its expires_at. A set that names a scope the caller does not hold itself is 403 OAUTH_SCOPE_REQUIRED: only a credential holding p0, settings or issue-create can grant that scope, even to a token that already holds it, since the set sent is the whole set. A personal token that lists projects gives a token that lists none no scope that the token does not hold already: 400 PROJECTS_REQUIRED, and it can still take scopes away. Each of them can be held alone and can be removed by omitting it; settings writes Dispatch settings. No token changes to or from read only: a set holding read, and any set for a read-only token, is 400 TOKEN_SCOPES_INPUT, since a person makes a new token for that. A token of another person's, one that GET leaves out of this request's list, or none, is 404 NOT_FOUND." +
		" A confirmed box sign-in token gets 403 BROWSER_SIGN_IN_REQUIRED on this route.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).updateAgentTokenScopes(arg0, arg1)
	},
	AuthorizeStoredSuccess: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 []byte) ([]byte, bool) {
		return (&Server{Server: s}).authorizeStoredAgentTokenV1(arg0, arg1, arg2)
	},
	GoingExempt:       core.GoingWriteNoToolYet,
	CreatesCredential: true,
	Successor:         core.SuccessorIs(http.MethodPatch, "/me/agent-tokens/{id}"),
	WriteClass:        routing.ScopeSession,
	ID:                &routing.IDRoute{Reason: "a personal agent token id"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.AgentToken{}, Request: updateAgentTokenScopesInput{},
	},
})
