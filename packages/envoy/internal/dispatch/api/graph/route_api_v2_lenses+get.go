package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/lenses", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/lenses"),
		Description: "The lenses on one part of an issue, on=<address> naming it, with their findings, risks and triggered chains, " +
			"in invocation order, as GET /api/v1/lenses answers them. Each chain lists at most 50 lenses and names " +
			"the next in stopped_at. Instead, chain=<lens address> reads only that lens's entire visible chain in " +
			"one request, in invocation order, with trigger links and stopped_at null. Reads load batches of 51. " +
			"Exactly one of on and chain is required. An unreadable node or lens, or a lens in no visible chain, " +
			"is 404 NOT_FOUND. The catalogue of lens kinds is GET /api/v2/lens-kinds.",
		Going:   goingapi.Declared{Label: "kind.id"},
		Handler: (&Server{Server: s}).listLensesV2, Resource: "lenses", Kind: routing.KindReport,
		Query: lensesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: nodeLenses{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.LensReadSelectorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		},
	}
})
