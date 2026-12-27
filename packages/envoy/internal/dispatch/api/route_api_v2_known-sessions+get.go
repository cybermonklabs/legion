package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/known-sessions", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightFiltered,
		Read:  declaredRead("GET /api/v1/agents/known"),
		Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) "+
			"Dispatch holds a visible record of, in the order asked and each once. Hidden and missing sessions "+
			"are omitted. For a caller who does not see every project, so is a session whose use Dispatch has not "+
			"recorded, unless GET /api/v2/agents lists it for them. "+
			"Identity follows the immutable initial project, not later work. A title follows its "+
			"last writer's protection: a hidden stored title is null and never falls back to an older listener "+
			"title. A listener title with no stored title requires complete-transcript access. "+
			"limit 1 to %d (default %d) and offset; {items, total, limit, offset}. "+
			"No id, more than %d, an invalid id or one longer than %d bytes is 400 INVALID_QUERY.",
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
