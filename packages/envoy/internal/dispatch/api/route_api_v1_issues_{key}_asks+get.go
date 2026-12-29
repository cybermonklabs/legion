package api

import (
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/asks",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "List an issue's asks, each with its newest reply; ?state= filters, and ?thread=1 adds each ask's thread (replies, edits, answers, followers, claimant, route, route_holder). " + threadPageDescription(
		"An ask's thread is the ask, each comment whose ask_id names it, and the answer and the resolution the ask holds now (a person's decline among them), each written by its actor at its own at; an answer or a resolution a later one replaced is no entry. Its row is the list's row with last_activity_at, and ?state= and ?thread=1 filter and shape the page as they filter and shape the list.",
		"The route takes no ?person=.") +
		" state accepts open, answered or all. all is the default and includes resolved asks. last_reply is " +
		"the newest comment on the ask, or null if it has no replies. Dispatch batches thread and answer " +
		"reads across the returned rows. Without thread=1, the unpaged list omits thread. A nonempty thread " +
		"value other than 1 returns 400 INVALID_ASK_THREAD. An empty thread value is the same as no value.",
	Handler:   askRoute((*askroutes.Routes).ListOfIssue),
	Successor: successorIs(http.MethodGet, "/issues/{key}/asks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, with its newest reply at the cut. ?thread=1 gives each thread as it stood at the cut. " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []displaymodel.IssueAskRow{}, Params: issueAsksQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: askroutes.AskThreadPage{}}},
	},
	AbsentFields: slices.Concat(asof.AskFields("/*"), asof.RouteReachFields("/*/thread"), asof.CommentFields("/*/thread/replies/*")),
})
