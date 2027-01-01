package asks

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/asks/{id}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Read one ask with its replies, edit history, answers and followers, plus claimant (the session holding its issue's claim) and route (its issue's route), whom a person's answer and replies also reach, and route_holder (the live session that route reaches now: the session itself or the role's holder); each is null when absent, route_holder also when nobody holds the route or the caller may not see who does, or when the Envoy listener did not answer, and all are null on a project document's ask." +
		" answers lists user-authored answers in write order, oldest first.",
	Handler:   askRoute((*askroutes.Routes).Get),
	Successor: core.SuccessorIs(http.MethodGet, "/asks/{id}"),
	ID:        &routing.IDRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route reads the ask at its newest state event at or before the cut, with the replies, the edits, the answers and the followers that it had then.", WriteNote: "The ask's anchor block is read through the document service. " + core.DocsCompactionNote},
	Judge:     &routing.JudgeAdmission{},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: askroutes.AskRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.AskFields("/ask"), asof.RouteReachFields(""), asof.CommentFields("/replies/*"), []asof.AbsentField{
		{Pointer: "/ask/anchor_block", Reason: asof.ReasonAnchorBlock},
	}),
})
