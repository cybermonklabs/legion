package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MyAnswersV2Query names a page of the caller's own answers and replies on /api/v2: the filters of a
// person's own history, and the labels that every item's issue carries.
type MyAnswersV2Query struct {
	ownhistory.V2Query
	Label []string `query:"label"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/answers", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsOwnAnswerTokenScopes, store.OwnerReadsOwnAgreementTokenNames},
		Read:       routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Description: "The caller's own answers and replies on asks across issues and project documents, newest " +
			"first, keyed by kind: an answer item carries the ask.answered event's answer, whether it is still the " +
			"ask's current one, event_id and answer_event_id, each the id of that event, through_token, the personal token it was made through " +
			"(its session, the token's name and its scopes), null for an answer given in the browser, and agreement, the " +
			"caller's agree mark on it, null where they made none; a reply item carries the reply. Each item has the " +
			"ask's question, kind, state, owner and deep link, waiting_on_person, the person whom the ask waits on, " +
			"null where it names nobody, and labels, the labels that its issue (the ask's issue, or the issue of the ask's " +
			"document) carries now, an empty list where it has none. Needs the person scope. An answer comes from an ask.answered event whose actor " +
			"is the user named in the answer, and restoring an answered block adds no item. An item of an issue carries " +
			"project and root: the topmost issue above it before the first one that the caller may not read, and the " +
			"issue itself where it has no parent that they may read. It is the same where the root filter names an " +
			"intermediate issue. What stands in a project that the caller's credential may not read, or on an ask that it " +
			"may not read, is in neither items nor total. The root filter stops at an issue there and leaves out everything below it, and root= of such an " +
			"issue answers as for an issue that does not exist. The items, their total, the caller's marks and what the " +
			"credential reads are read in one snapshot. " + ownhistory.V2QueryDescription + " label=, repeatable, " +
			"keeps the items whose issue carries every label named, whatever its case, and so leaves out an item of a " +
			"document of no issue; an empty or too long label, or too many, is 400 LABELS_INPUT. The label filter narrows " +
			"the items and the total alike. limit is an integer from 1 to 200 " +
			"(default 50) and offset an integer of 0 or more, and any other value is 400 INVALID_LIMIT or INVALID_OFFSET. " +
			"The answer is {items, total, limit, offset}, total exact also on a page past the last item.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			query := core.V2Query[MyAnswersV2Query](r)
			picks, err := core.LabelFilter(query.Label)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			(&Server{Server: s}).AskRoutes().ListMyAnswersV2(w, r, query.V2Query, picks)
		},
		Resource: "answers", Kind: routing.KindCollection,
		Query:    MyAnswersV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[askroutes.MyAnswerItemV2]{}},
		List:     routing.ListBounds{Default: ownhistory.DefaultLimit, Max: ownhistory.MaxLimit},
		Refusals: core.ListRefusals(ownhistory.V2FiltersRefusal, core.LabelsInvalidRefusal),
	}
})
