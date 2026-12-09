package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/asks",
	Auth:    authAny,
	Description: "List an issue's asks, each with its newest reply; ?state= filters by the state the ask holds now, all (the default), open, answered or resolved (closed without an answer: declined, retracted or withdrawn), and ?thread=1 adds each ask's thread (replies, rewordings, answers, followers, claimant, route, route_holder); any other state is 400 INVALID_ASK_STATE. " + threadPageDescription(askThreadRoute,
		"An ask's thread is the ask, each comment whose ask_id names it, and the answer and the resolution the ask holds now (a person's decline among them), each written by its actor at its own at; an answer or a resolution a later one replaced is no entry. The thread's first entry is the ask. Its row is the list's row with last_activity_at, and ?state= and ?thread=1 filter and shape the page as they filter and shape the list. ?q= reads the ask's question, its options and its answer, and each comment's body.",
		"The route takes no ?person=. ?kind= keeps the asks of the kinds it names, given once for each kind wanted: approval, a request for approval; decision, any other ask that carries block_id and block_artifact, a question written as a document's decision block; and question, every other ask."),
	Handler:   (*server).listIssueAsks,
	Successor: successorIs(http.MethodGet, "/issues/{key}/asks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, with its newest reply at the cut. ?thread=1 gives each thread as it stood at the cut. " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []issueAskRow{}, Params: issueAsksQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: askThreadPage{}}},
	},
})
