package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightFiltered,
		Resource: "settings", Kind: routing.KindSingleton, Read: core.ReadNoHistory,
		Description: "The settings of this Dispatch, each part that include names. include=merge_bot adds merge_bot: for each repository " +
			"that the merge window serves in this Dispatch, by owner/name in lower case, whether an operator's stop of the merge bot's " +
			"landings stands (stopped), and the reason, updated_by and updated_at of the last stop or resume, each null where nobody " +
			"ever stopped the landings there. While a stop stands, the merge bot posts no merge-bot success and sends no merge call in " +
			"the repository. A read that names no part answers {}. A restricted member gets the settings without merge_bot, and no refusal. " +
			"404 FEATURE_OFF where this Dispatch holds no merge bot records.",
		Handler: (&Server{Server: s}).getSettings,
		Query:   settingsQuery{},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: settingsAnswer{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
