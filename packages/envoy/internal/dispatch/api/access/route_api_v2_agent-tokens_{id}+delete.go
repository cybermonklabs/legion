package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/agent-tokens/{id}", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight:      routing.SightDeployment,
		OwnerRules: []ownerrule.Rule{store.OwnerRevokesAnyPersonalToken},
		Description: "Revoke any person's personal agent token, as an administrator (DISPATCH_ADMINS), at a browser or " +
			"with a credential that holds the person and approve scopes and lists no project. It fails authentication with 401 TOKEN_REVOKED " +
			"from then on, and stays in its owner's list with its revoked_at and the administrator as its revoked_by. " +
			"204, a token revoked already included, which keeps its first revoke. Any other caller that holds both, " +
			"an administrator's credential that lists a project included, is answered 404 AGENT_TOKEN_NOT_FOUND for " +
			"every id, as an administrator is for an id that is no token.",
		RefusalForm:         routing.RefusalProblem,
		Handler:             (&Server{Server: s}).revokeAnyAgentTokenV2,
		AuthorizeRequestKey: (&Server{Server: s}).authorizeAgentTokenRevokeKey,
		GoingExempt:         goingWriteTokenRevoke,
		Resource:            "agent-tokens", Kind: routing.KindItem, Key: "{id}",
		Shape:    core.RouteShape{Status: http.StatusNoContent},
		Scope:    routing.ScopeDeployment,
		IDs:      v2TokenIDs(),
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, agentTokenMissingRefusal},
	}
})
