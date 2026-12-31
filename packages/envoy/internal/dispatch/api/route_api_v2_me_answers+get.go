package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:     core.SightUntilPrivateForAPI,
		Read:      s.DeclaredRead("GET /api/v1/me/answers"),
		NoSession: true,
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (with the original ask.answered event ID, its recorded act, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, state, owner and deep link. Use session for the recorded session " +
			"and token_id for the stable ID of the recorded credential. When both are supplied, each row must match both. " +
			"Dispatch uses the credential to identify the caller and determine access. Needs the person scope. " +
			"Use limit 1 to 200 (default 50) and offset. Returns {items, total, limit, offset}.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().ListMyAnswersV2(w, r, core.V2Query[askroutes.MyAnswersV2Query](r))
		},
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    askroutes.MyAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.MyAnswerItem]{}},
		List:     core.ListBoundsForAPI{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals: core.ListRefusals(),
	}
})
