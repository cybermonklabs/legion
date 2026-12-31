package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightUntilPrivate,
		Read:  s.DeclaredRead("GET /api/v1/me/answers"),
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (an ask.answered event's answer, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Needs the person scope. limit 1 to " +
			"200 (default 50) and offset; {items, total, limit, offset}.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().ListMyAnswersV2(w, r, core.V2Query[askroutes.MyAnswersV2Query](r))
		},
		Resource: "answers", Kind: routing.KindCollection,
		Query:       askroutes.MyAnswersV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.MyAnswerItem]{}},
		List:        routing.ListBounds{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
