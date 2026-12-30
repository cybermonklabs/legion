package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/known",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightFilteredForAPI,
	Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) Dispatch holds a visible record of: {sessions: [{session_id, title}]} in the order asked, each once. Hidden sessions are omitted like missing sessions. For a caller who does not see every project, so is a session whose use Dispatch has not recorded, unless GET /api/v1/agents lists it for them. Identity follows the immutable initial project, not later work. The title follows its last writer's protection; a hidden stored title is null and never falls back to an older listener title. A listener title with no stored title is shown only when the caller may read the complete transcript. A record is a listed session, its event, targeted message, delivery, file or followed ask. No id, more than %d, an invalid id or one longer than %d bytes is 400 INVALID_QUERY.",
		contracts.KnownSessionsMax, contracts.KnownSessionsMax, core.KnownSessionIDMax,
	),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listKnownSessions(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/known-sessions"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: knownSessions{}, Params: knownSessionsQuery{},
	},
})
