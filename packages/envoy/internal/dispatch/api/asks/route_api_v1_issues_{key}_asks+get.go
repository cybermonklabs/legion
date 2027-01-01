package asks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/asks",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "List an issue's asks, each with its newest reply; ?state= filters, and ?thread=1 adds each ask's thread (replies, edits, answers, followers, claimant, route, route_holder). " + core.ThreadPageDescription(
		"An ask's thread is the ask, each comment whose ask_id names it, and the answer and the resolution the ask holds now (a person's decline among them), each written by its actor at its own at; an answer or a resolution a later one replaced is no entry. Its row is the list's row with last_activity_at, and ?state= and ?thread=1 filter and shape the page as they filter and shape the list.",
		"The route takes no ?person=.") +
		" state accepts open, answered or all. all is the default and includes resolved asks. last_reply is " +
		"the newest comment on the ask, or null if it has no replies. Dispatch batches thread and answer " +
		"reads across the returned rows. Without thread=1, the unpaged list omits thread. A nonempty thread " +
		"value other than 1 returns 400 INVALID_ASK_THREAD. An empty thread value is the same as no value.",
	Handler: func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		(&Server{Server: s}).listIssueAsks(w, r)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/asks").ThreadsAt("/issues/{key}/ask-threads"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, with its newest reply at the cut. ?thread=1 gives each thread as it stood at the cut. " + core.AsOfThreadPageAtACut},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []displaymodel.IssueAskRow{}, Params: issueAsksQuery{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: askroutes.AskThreadPage{}}},
	},
	AbsentFields: slices.Concat(asof.AskFields("/*"), asof.RouteReachFields("/*/thread"), asof.CommentFields("/*/thread/replies/*")),
})
