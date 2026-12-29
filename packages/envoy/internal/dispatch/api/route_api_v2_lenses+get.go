package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/lenses", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		RefusalForm: RefusalProblem,
		Sight:       sightUntilPrivate,
		Read:        s.declaredRead("GET /api/v1/lenses"),
		Description: "The lenses on one node, on=<address>, with their findings, risks and triggered chains, " +
			"in invocation order, as GET /api/v1/lenses answers them. Each chain lists at most 50 lenses and names " +
			"the next in stopped_at. Instead, chain=<lens address> reads only that lens's entire visible chain in " +
			"one request, in invocation order, with trigger links and stopped_at null. Reads load batches of 51. " +
			"Exactly one of on and chain is required. An unreadable node or lens, or a lens in no visible chain, " +
			"is 404 NOT_FOUND. The catalogue of lens kinds is GET /api/v2/lens-kinds.",
		Handler: s.listLensesV2, Resource: "lenses", Kind: kindReport,
		Query: lensesV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: nodeLenses{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.LensReadSelectorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		},
	}
})
