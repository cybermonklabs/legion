package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}/my-answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightPathForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAnswerTokenScopes},
		Read:       core.ReadNoHistory,
		NoSession:  true,
		Description: "The caller's own answers and replies on one ask, newest first. Each answer names its original " +
			"answer event ID. Use session for the recorded session and token_id for the stable ID of the " +
			"recorded credential. When both are supplied, each row must match both. The filters leave the " +
			"caller's identity and visibility unchanged. The limit is 1 to 200, with a default of 50.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().ListMyAskAnswersV2(w, r, core.V2Query[askroutes.MyAskAnswersV2Query](r))
		},
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    askroutes.MyAskAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[askroutes.MyAskAnswerRow]{}},
		List:     core.ListBoundsForAPI{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		IDs:      v2AskIDs(),
		Refusals: append(core.ListRefusals(), core.AskMissingRefusal),
	}
})
