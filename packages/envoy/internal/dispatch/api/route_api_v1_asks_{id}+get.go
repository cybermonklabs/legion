package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/asks/{id}",
	Auth:    authAny,
	Description: "Read one ask with its replies, edit history, answers and followers, plus claimant (the session holding its issue's claim) and route (its issue's route), whom a person's answer and replies also reach, and route_holder (the live session that route reaches now: the session itself or the role's holder); each is null when absent, route_holder also when nobody holds the route or the Envoy listener did not answer, and all are null on a project document's ask." +
		" answers lists user-authored answers in write order, oldest first." +
		" An ask on a document is held to the document's project, as the document's own ask list is: where the " +
		"caller does not read that project, the route answers 404 NOT_FOUND, as for an id no ask holds, unless " +
		"the caller is a party to the ask. A party is the person the ask waits on, or a person whose own Inbox " +
		"thread row holds the ask (GET /api/v1/me/replies), read only from a credential that holds the person " +
		"scope, as the person it acts for. A token is held to the projects it reads itself, not to the projects " +
		"its person reads at a browser. The caller's access and the ask's parties are read as they stand today, " +
		"also for a read at a cut.",
	Handler:   (*server).getAsk,
	Successor: successorIs(http.MethodGet, "/asks/{id}"),
	// The read goes through loadAsk or loadAskOwner, whose missing row is writeHandlerError's
	// NOT_FOUND.
	ID:    &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the ask at its newest state event at or before the cut, with the replies, the edits, the answers and the followers that it had then.", WriteNote: "The ask's anchor block is read through the document service. " + docsCompactionNote},
	Shape: routeShape{Status: http.StatusOK, Response: askRead{}, Params: asOfQuery{}},
})
