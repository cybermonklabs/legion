package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAnswerTokenScopes},
		Read:       core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
		NoSession:  true,
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first: each item is an answer (an ask.answered event's answer, and whether it is still the ask's current " +
			"one) or a reply, with the ask's question, kind, state, owner and deep link. Needs the person scope. An answer " +
			"comes from an ask.answered event whose actor is the user named in the answer, and restoring an answered block " +
			"adds no item. An answer carries answer_event_id and event_id, both the id of that event, and through_token where the person's " +
			"agent gave it: its session, the token's name and its scopes. waiting_on_person is the person whom the ask " +
			"waits on. An item of an issue carries project and root: the topmost issue above it before the first one that " +
			"the caller may not read, and the issue itself where it has no parent that they may read. It is the same where " +
			"the root filter names an intermediate issue. What stands in a project that the caller may not read is in " +
			"neither items nor total. The root filter stops at an issue there and leaves out everything below it, and root= " +
			"of such an issue answers as for an issue that does not exist. " + ownhistory.V2QueryDescription + " limit is an integer from 1 to 200 " +
			"(default 50) and offset an integer of 0 or more, and any other value is 400 INVALID_LIMIT or INVALID_OFFSET. " +
			"Use session for the recorded session and token_id for the stable ID of the recorded credential. " +
			"When both are supplied, each row must match both. Dispatch uses the credential to identify the caller and determine access. " +
			"The answer is {items, total, limit, offset}, total exact also on a page past the last item.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().ListMyAnswersV2(w, r, core.V2Query[askroutes.MyAnswersV2Query](r))
		},
		Resource: "answers", Kind: core.KindCollectionForAPI,
		Query:    askroutes.MyAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[displaymodel.MyAnswerV2]{}},
		List:     core.ListBoundsForAPI{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals: core.ListRefusals(ownhistory.V2FiltersRefusal),
	}
})
