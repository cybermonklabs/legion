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
		Method: http.MethodDelete, Pattern: "/tokens/{id}", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOwnForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens, store.OwnerRevokesAnyPersonalToken},
		Description: "Revoke a personal agent token. The caller's own needs the person and approve scopes. Anybody's needs an " +
			"administrator (DISPATCH_ADMINS) as well, at a browser or with a credential that lists no project and is no " +
			"approve-only token. It fails authentication with 401 TOKEN_REVOKED from then on, and stays in its owner's list " +
			"with its revoked_at and, as its revoked_by, the person who revoked it. 204, a token revoked already included, " +
			"which keeps its first revoke. 404 AGENT_TOKEN_NOT_FOUND, in the same words, for an id that is no token and for " +
			"one that this caller may not revoke, such as an own token that GET leaves out of this request's list.",
		Handler:                (&Server{Server: s}).revokeTokenV2,
		AuthorizeRequestKey:    (&Server{Server: s}).authorizeTokenRevokeKeyV2,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredTokenRevokeV2,
		Going:                  goingapi.Declared{Own: goingapi.OwnAccess, LeftOut: "it revokes an agent token"},
		Resource:               "tokens", Kind: core.KindItemForAPI, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		ApproveOnly: true,
		Scope:       core.ScopeSessionForAPI,
		IDs:         v2TokenIDs(),
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, agentTokenMissingRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
