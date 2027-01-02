package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/agents/known",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightFiltered,
	OwnerRules: []store.OwnerRule{store.OwnerFindsKnownSessions},
	Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) Dispatch holds any record of, so a page links a dispatch://agent/<session id> reference only where that conversation exists, an ended session's included: {sessions: [{session_id, title}]} in the order asked, each once, and no row for an id with no record. A record is the registry copy GET /api/v1/agents lists (whatever its age), an event the session wrote, a message targeted at it, a message or comment delivery to it, a file or image of its conversation, or an ask it follows; title is the registry copy's, null where that copy lists the session with none or does not list it. "+limitedMembersKnownText+" No id, more than %d, a value that is no session id, or one longer than %d bytes, the longest session id a reference in text names, is 400 INVALID_QUERY naming the parameter; a parameter it does not take is read by nothing. Every authenticated caller reads it. A session the caller may not see gets no row, as one with no record."+
		" The page queries this route for agent references that GET /api/v1/agents does not list. It links a "+
		"reference only if this response includes its session.",
		contracts.KnownSessionsMax, contracts.KnownSessionsMax, core.KnownSessionIDMax,
	),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listKnownSessions(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/known-sessions"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: knownSessions{}, Params: knownSessionsQuery{},
	},
})
