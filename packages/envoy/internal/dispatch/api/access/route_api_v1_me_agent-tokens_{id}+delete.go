package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodDelete,
	Pattern:    "/api/v1/me/agent-tokens/{id}",
	Caller:     routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:      routing.SightOwn,
	OwnerRules: []ownerrule.Rule{store.OwnerManagesPersonalTokens},
	Description: "Revoke a personal agent token, read-only or not; a revoked token answers 401 TOKEN_REVOKED." +
		" A token that does not exist, belongs to a different person or is one that GET leaves out of this request's list returns 404 NOT_FOUND. The " +
		"BROWSER_SIGN_IN_REQUIRED refusal for a confirmed box sign-in token does not apply to revocation.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).revokeAgentToken(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodDelete, "/tokens/{id}"),
	WriteClass:  routing.ScopeSession,
	ID:          &routing.IDRoute{Reason: "a personal agent token id"},
	ApproveOnly: true,
	Shape:       core.RouteShape{Status: http.StatusNoContent},
})
