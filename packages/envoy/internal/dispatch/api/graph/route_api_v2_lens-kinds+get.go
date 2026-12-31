package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/lens-kinds", Caller: routing.Caller{Kind: routing.CallerNone}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  s.DeclaredRead("GET /api/v1/schema/blocks"),
		Description: "The lens catalogue by id: each kind's id, ref, words and sources, as lens_kinds on " +
			"GET /api/v1/schema/blocks. Read from the store on every request, so a new kind needs no restart. " +
			"Dispatch-Trees: 1 adds the words and source texts' display trees. With no limit, reads the whole " +
			"catalogue; limit (1 or more) and offset select a page. Answers {items, total, limit, offset}.",
		Handler: (&Server{Server: s}).listLensKindsV2, Resource: "lens-kinds", Kind: routing.KindCollection,
		Query: lensKindsQuery{}, List: routing.ListBounds{Whole: true},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: lensKindsRead{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
