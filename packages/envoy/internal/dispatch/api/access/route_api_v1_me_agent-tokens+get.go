package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/agent-tokens",
	Caller:  core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:   core.SightOwnForAPI,
	Description: "List the caller's personal agent tokens, newest first, each with the scopes it holds and its expires_at: a read-only token's scopes hold read." +
		" The response lists metadata and scopes for read-only and writable personal tokens together.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).listAgentTokens(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me/agent-tokens"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []model.AgentToken{}},
})
