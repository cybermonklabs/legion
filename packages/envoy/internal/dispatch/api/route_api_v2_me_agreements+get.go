package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/agreements", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAgreementTokenNames},
		Read:       core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
		Description: "The caller's own agree marks on the answers of the asks the caller reads, newest mark first: each " +
			"item names the marked answer by its ask_id and answer_event_id, with answer_at, when the answer was given, " +
			"agreed_at, when the mark's maker marked it, current, whether it is still the ask's current answer, change, " +
			"the first answer the ask took after it (its answer_event_id, at and the actor that gave it), absent while " +
			"it took none, and through_token, the agent that made the mark, a personal token or a signed-in session (its " +
			"session, and token_name for a personal token), absent on a mark made in the browser: only a mark without " +
			"through_token is the person's own agreement. ask narrows the list to the asks whose whole ids it names, at " +
			"most 200, separated by commas; one the caller does not read has no item, as one nobody made, and a value " +
			"that is no ask id is 400 INVALID_QUERY. Needs the person scope. limit 1 to 200 (default 50) and offset; " +
			"{items, total, limit, offset}.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().ListMyAgreementsV2(w, r, core.V2Query[askroutes.MyAgreementsV2Query](r))
		},
		Resource: "agreements", Kind: core.KindCollectionForAPI,
		Query:       askroutes.MyAgreementsV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.MyAgreementRow]{}},
		List:        core.ListBoundsForAPI{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals:    core.ListRefusals(apicode.Refusal{Condition: apicode.AgreementsAsksInvalid, Code: apicode.InvalidQuery}),
		RefusalForm: core.RefusalProblem,
	}
})
