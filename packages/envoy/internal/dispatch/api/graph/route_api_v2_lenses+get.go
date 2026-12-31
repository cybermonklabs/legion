package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/lenses", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  s.DeclaredRead("GET /api/v1/lenses"),
		Description: "The lenses on one node, on=<address>, with their findings, risks and triggered chains, " +
			"in invocation order, as GET /api/v1/lenses answers them. Each chain lists at most 50 lenses and names " +
			"the next in stopped_at. Instead, chain=<lens address> reads only that lens's entire visible chain in " +
			"one request, in invocation order, with trigger links and stopped_at null. Reads load batches of 51. " +
			"Exactly one of on and chain is required. An unreadable node or lens, or a lens in no visible chain, " +
			"is 404 NOT_FOUND. The catalogue of lens kinds is GET /api/v2/lens-kinds.",
		Handler: (&Server{Server: s}).listLensesV2, Resource: "lenses", Kind: core.KindReportForAPI,
		Query: lensesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: nodeLenses{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.LensReadSelectorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		},
		RefusalForm: core.RefusalProblem,
	}
})
