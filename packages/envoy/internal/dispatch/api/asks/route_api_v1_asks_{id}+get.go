package asks

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/asks/{id}",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Read one ask with its replies, edit history, answers and followers, plus claimant (the session holding its issue's claim) and route (its issue's route), whom a person's answer and replies also reach, and route_holder (the live session that route reaches now: the session itself or the role's holder); each is null when absent, route_holder also when nobody holds the route or the caller may not see who does, or when the Envoy listener did not answer, and all are null on a project document's ask." +
		" answers lists user-authored answers in write order, oldest first." +
		" When an approval request event matches the document versions, approval_requested_at gives its time and approval_request_seq gives its sequence in the issue or project document.",
	Handler:   askRoute((*askroutes.Routes).Get),
	Successor: core.SuccessorIs(http.MethodGet, "/asks/{id}"),
	ID:        &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the ask at its newest state event at or before the cut, with the replies, the edits, the answers and the followers that it had then.", WriteNote: "The ask's anchor block is read through the document service. " + core.DocsCompactionNote},
	Judge:     &core.JudgeAdmission{},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: askroutes.AskRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.AskFields("/ask"), asof.RouteReachFields(""), asof.CommentFields("/replies/*"), []asof.AbsentField{
		{Pointer: "/ask/anchor_block", Reason: asof.ReasonAnchorBlock},
	}),
})
