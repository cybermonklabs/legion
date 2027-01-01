package asks

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/me/answers",
	Caller:     core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:      core.SightOpenOnlyForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerReadsOwnAnswerTokenScopes},
	Description: fmt.Sprintf("The caller's own answers and replies on asks across issues and project documents, newest first: each row is an answer (the ask.answered event's answer, and whether it is still the ask's current one) or a reply, with the ask's question, state, owner and deep link; pages with limit (1-%d, default %d) and offset; {rows, total, limit, offset}.",
		ownhistory.MaxLimit, ownhistory.DefaultLimit) +
		" A row is an answer with current, or a reply. Each row gives the ask's question, kind, state, owner, " +
		"and deep link. An answer row comes from an ask.answered event whose actor is the user named in " +
		fmt.Sprintf("the answer. Restoring an answered block does not add a row. limit is 1 to %d and defaults to %d. ",
			ownhistory.MaxLimit, ownhistory.DefaultLimit) +
		"offset is a non-negative integer. An invalid limit or offset returns 400 INVALID_QUERY." +
		" project is repeatable and matches any named project, standalone project documents included. root names " +
		"an issue and matches it and every issue below it, their documents included; a standalone project document " +
		"has no issue tree. through_token is yes for a recorded agent act, no for the person directly, and any other " +
		"value matches the token name recorded at the act. since and until are inclusive RFC 3339 bounds on the " +
		"recorded write's time; a malformed bound, or since after until, returns 400 INVALID_QUERY. The filters " +
		"combine before the total and the page are read. What stands in a project that the caller may not read is in " +
		"neither rows nor total. The root filter stops at an issue there and leaves out everything below it, and root= " +
		"of such an issue answers as for an issue that does not exist. Issue rows also carry optional project and root keys, " +
		"root being the topmost issue above it before the first one that the caller may not read, and the issue itself " +
		"where it has no parent that they may read, even when the filter starts at an intermediate issue. " +
		"GET /api/v2/me/answers takes the same filters as project, root, through_token (true or false), token_name (the " +
		"token's name), from, and to, which is exclusive.",
	Handler:   askRoute((*askroutes.Routes).ListMyAnswers),
	Successor: core.SuccessorIs(http.MethodGet, "/me/answers"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the caller's answers and replies written by the cut, with the question, answer state, owner and recipient at the cut. Filters apply before the total and page are read. The current flag refers to the ask's answer at the cut."},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: displaymodel.MyAnswersResponse{}, Params: core.MyHistoryQuery{}},
	AbsentFields: []asof.AbsentField{
		{Pointer: "/rows/*/question", Reason: asof.ReasonAskWording},
		{Pointer: "/rows/*/question_tree", Reason: asof.ReasonAskWording},
		{Pointer: "/rows/*/waiting_on_person", Reason: asof.ReasonProjectDefault},
		{Pointer: "/rows/*/through_token/scopes", Reason: "The act did not record token scopes."},
		{Pointer: "/rows/*/reply/body", Reason: "The records at the cut do not give the reply body, or its author deleted it after the cut."},
		{Pointer: "/rows/*/reply/body_tree", Reason: "The records at the cut do not give the reply body, or its author deleted it after the cut."},
		{Pointer: "/rows/*/reply/deleted_at", Reason: "The author deleted this reply after the cut."},
		{Pointer: "/rows/*/reply/deleted_by", Reason: "The author deleted this reply after the cut."},
	},
})
