package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/known",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightFiltered,
	Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) Dispatch holds a visible record of: {sessions: [{session_id, title}]} in the order asked, each once. Hidden sessions are omitted like missing sessions. For a caller who does not see every project, so is a session whose use Dispatch has not recorded, unless GET /api/v1/agents lists it for them. Identity follows the immutable initial project, not later work. The title follows its last writer's protection; a hidden stored title is null and never falls back to an older listener title. A listener title with no stored title is shown only when the caller may read the complete transcript. A record is a listed session, its event, targeted message, delivery, file or followed ask. No id, more than %d, an invalid id or one longer than %d bytes is 400 INVALID_QUERY.",
		contracts.KnownSessionsMax, contracts.KnownSessionsMax, knownSessionIDMax,
	),
	Handler:   (*server).listKnownSessions,
	Successor: successorIs(http.MethodGet, "/known-sessions"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: knownSessions{}, Params: knownSessionsQuery{},
	},
})
