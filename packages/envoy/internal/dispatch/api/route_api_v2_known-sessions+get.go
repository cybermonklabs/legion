package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/known-sessions", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  declaredRead("GET /api/v1/agents/known"),
		Description: fmt.Sprintf("Look up the requested session IDs using repeated id parameters (1 to %d). "+
			"Dispatch returns a session only when it holds a record for that session and the caller can reach its "+
			"proved registration. This includes eligible stopped sessions. Results follow the order asked, each once. "+
			"Dispatch matches its registry copy, authored events, targeted messages, message or comment deliveries, "+
			"conversation files or images, and ask followers. The title comes from the registry copy and is null "+
			"when the copy has no title for that session. limit 1 to %d (default %d) and offset. The response is "+
			"{items, total, limit, offset}, with total counting only sessions the caller can see. No id, more than %d IDs, "+
			"an invalid ID, or one longer than %d bytes is 400 INVALID_QUERY naming the parameter.",
			contracts.KnownSessionsMax, contracts.KnownSessionsMax, contracts.KnownSessionsMax,
			contracts.KnownSessionsMax, knownSessionIDMax),
		Handler:  s.listKnownSessionsV2,
		Resource: "known-sessions", Kind: kindCollection,
		Query:    knownSessionsV2Query{},
		List:     listBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape:    routeShape{Status: http.StatusOK, Response: page[knownSession]{}},
		Refusals: listRefusals(),
	}
})
