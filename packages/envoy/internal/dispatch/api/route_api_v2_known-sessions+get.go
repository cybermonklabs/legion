package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/known-sessions", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  s.DeclaredRead("GET /api/v1/agents/known"),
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
			contracts.KnownSessionsMax, core.KnownSessionIDMax),
		Handler:  (&server{Server: s}).listKnownSessionsV2,
		Resource: "known-sessions", Kind: core.KindCollectionForAPI,
		Query:    knownSessionsV2Query{},
		List:     core.ListBoundsForAPI{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[core.KnownSession]{}},
		Refusals: core.ListRefusals(),
	}
})
