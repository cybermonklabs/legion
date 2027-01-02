package delivery

import (
	"net/http"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-window/labels", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "labels", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: mergebotops.LabelWrites +
			" A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"This route reads stored writes and makes no GitHub request.",
		Handler:  (&Server{Server: s}).getMergeWindowLabels,
		Query:    mergeBotDayQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeWindowLabelsV2{}},
		Refusals: mergeWindowDecisionsRefusals,
	}
})
