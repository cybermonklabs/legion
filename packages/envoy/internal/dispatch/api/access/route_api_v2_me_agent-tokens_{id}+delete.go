package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/me/agent-tokens/{id}", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOwnForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
		Description: "Revoke one of the caller's personal agent tokens: it is marked revoked, keeping its first " +
			"revoked_at and staying listed, and fails authentication with 401 TOKEN_REVOKED from then on. 204, a " +
			"token revoked already included. Needs the person and approve scopes. 404 AGENT_TOKEN_NOT_FOUND for an " +
			"id that is no token of the caller's, another person's and one that GET leaves out of this request's list among them.",
		Handler:                (&Server{Server: s}).revokeAgentTokenV2,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredAgentTokenV2,
		Resource:               "agent-tokens", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		ApproveOnly: true,
		Scope:       core.ScopeSessionForAPI,
		IDs:         v2TokenIDs(),
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, agentTokenMissingRefusal},
		RefusalForm: core.RefusalProblem,
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, LeftOut: "it revokes an agent token"},
	}
})
