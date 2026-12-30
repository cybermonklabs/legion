package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/agent-tokens/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn,
		Description: "Revoke one of the caller's personal agent tokens: it is marked revoked, keeping its first " +
			"revoked_at and staying listed, and fails authentication with 401 TOKEN_REVOKED from then on. 204, a " +
			"token revoked already included. Needs the person and approve scopes. 404 AGENT_TOKEN_NOT_FOUND for an " +
			"id that is no token of the caller's, another person's among them.",
		Handler:  (&Server{Server: s}).revokeAgentTokenV2,
		Resource: "agent-tokens", Kind: routing.KindItem, Key: "{id}",
		Shape:    core.RouteShape{Status: http.StatusNoContent},
		Scope:    routing.ScopeSession,
		IDs:      v2TokenIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, agentTokenMissingRefusal},
	}
})
