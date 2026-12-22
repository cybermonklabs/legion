package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/asks/{id}", ProjectOf: projectPathAsk,
	Auth: authAny,
	Description: "Read one ask with its replies, edit history, answers and followers, plus claimant (the session holding its issue's claim) and route (its issue's route), whom a person's answer and replies also reach, and route_holder (the live session that route reaches now: the session itself or the role's holder); each is null when absent, route_holder also when nobody holds the route or the Envoy listener did not answer, and all are null on a project document's ask." +
		" answers lists user-authored answers in write order, oldest first.",
	Handler:   (*server).getAsk,
	Successor: successorIs(http.MethodGet, "/asks/{id}"),
	// The read goes through loadAsk or loadAskOwner, whose missing row is writeHandlerError's
	// NOT_FOUND.
	ID:         &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	SeenTarget: SeenAsk,
	Read:       readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the ask at its newest state event at or before the cut, with the replies, the edits, the answers and the followers that it had then.", WriteNote: "The ask's anchor block is read through the document service. " + docsCompactionNote},
	Shape:      routeShape{Status: http.StatusOK, Response: askRead{}, Params: asOfQuery{}},
	AbsentFields: slices.Concat(asof.AskFields("/ask"), asof.RouteReachFields(""), asof.CommentFields("/replies/*"), []asof.AbsentField{
		{Pointer: "/ask/anchor_block", Reason: asof.ReasonAnchorBlock},
	}),
})
