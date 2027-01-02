package delivery

import (
	"net/http"
	"slices"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/shadow", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "shadow", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: mergebotops.Shadow.Huma.Description,
		Handler:     (&Server{Server: s}).getMergeBotShadow,
		Query:       mergeBotDayQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: mergeBotShadowV2{}, Also: mergeBotShadowAnswers},
		Refusals: append(slices.Clone(mergeBotGroupDayRefusals), core.GitHubAppKeyMissingRefusal, core.GitHubReadFailedRefusal,
			apicode.Refusal{Condition: apicode.MergeBotRepositoryUnserved, Code: apicode.NotFound}),
	}
})
