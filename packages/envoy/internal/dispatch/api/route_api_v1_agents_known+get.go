package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/agents/known",
	Auth:    authAny,
	Sight:   sightFiltered,
	Description: fmt.Sprintf("Look up the requested session IDs using repeated id parameters (1 to %d). "+
		"Dispatch returns a session only when it holds a record for that session and the caller can reach its proved "+
		"registration. This includes eligible stopped sessions. The response is {sessions: [{session_id, title}]} "+
		"in the order asked, each once. Dispatch matches its registry copy, authored events, targeted messages, "+
		"message or comment deliveries, conversation files or images, and ask followers. The title comes from the "+
		"registry copy and is null when the copy has no title for that session. No id, more than %d IDs, an invalid ID, "+
		"or one longer than %d bytes is 400 INVALID_QUERY naming the parameter.",
		contracts.KnownSessionsMax, contracts.KnownSessionsMax, knownSessionIDMax,
	),
	Handler:   (*server).listKnownSessions,
	Successor: successorIs(http.MethodGet, "/known-sessions"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: knownSessions{}, Params: knownSessionsQuery{},
	},
})
