package asks

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/asks/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/asks/{id}"), "At a cut the route reads the ask at its newest state event at or before the cut, with its newest reply then, "+
			"and include=thread the replies, the edits, the answers and the followers that it had then. An ask opened after the cut is 404 ASK_NOT_FOUND."),
		Judge: &routing.JudgeAdmission{Queries: []url.Values{{}}},
		Description: "Read one ask, as the lists of asks answer it, with the block position of its anchor. " + conversationkit.AskRowText +
			" Its thread's claimant is the session holding its issue's claim and route its issue's route, whom a person's " +
			"answer and replies also reach, and route_holder the session that route reaches now, live or one that has " +
			"missed its heartbeats (route_status holder_unresponsive): the session itself or " +
			"the role's holder; each is null when absent, route_holder also when nobody holds the route or the caller " +
			"may not see who does or the role's project, or when the Envoy listener did not answer, and all are null on a project document's ask. " +
			"moved_to, where the ask became another item by a change of its kind, is the canonical dispatch:// address of the " +
			"last item of that chain of changes, and is absent where the caller may not see that item. 404 ASK_NOT_FOUND for an id no ask has.",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&Server{Server: s}).AskRoutes().GetV2(w, r, core.V2Query[askroutes.AskReadV2Query](r), !core.JudgeCalls(r.Context()))
		},
		Resource: "asks", Kind: routing.KindItem, Key: "{id}",
		Query:        askroutes.AskReadV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: displaymodel.AskReadV2{}},
		IDs:          v2AskIDs(),
		AbsentFields: append(askroutes.LeftOutV2(""), asof.AbsentField{Pointer: "/anchor_block", Reason: asof.ReasonAnchorBlock}, asof.AbsentField{Pointer: "/moved_to", Reason: asof.ReasonGraph}),
		Authorities:  []routing.AuthorityRule{conversationkit.AskMarkAuthority},
		Refusals:     []apicode.Refusal{core.UndeclaredKeyRefusal, core.AskMissingRefusal, core.ActingSessionMismatchRefusal},
	}
})
