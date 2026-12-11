package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/asks",
	Auth:    authAny,
	Description: "List an issue's asks, each with its newest reply; ?state= filters, and ?thread=1 adds each ask's thread (replies, edits, answers, followers, claimant, route, route_holder). " + threadPageDescription(
		"An ask's thread is the ask, each comment whose ask_id names it, and the answer and the resolution the ask holds now (a person's decline among them), each written by its actor at its own at; an answer or a resolution a later one replaced is no entry. Its row is the list's row with last_activity_at, and ?state= and ?thread=1 filter and shape the page as they filter and shape the list.",
		"The route takes no ?person=.") +
		" ?replies=heads, absent by default and taking ?order=activity and ?thread=1, answers the page as AskThreadHeadsPage: each ask and every member of its thread but its replies as the page answers them, each reply that quotes and whose parent's record is on no text (an ask's record is on text where the ask is anchored, and a reply that quotes begins a record on text) whole, and every other CommentHead, with none of its words and words_omitted: true. ?words=none, absent by default and taking neither ?order=activity nor ?thread=1, answers the list as AskWordsOmitted rows: each ask's id, issue_key, kind, state, block_id, block_artifact and created_at, its answer's id and selected, its options' ids, its resolution's kind, and words_omitted: true, with none of its words and no trees. Another value of either, a repeat, or either option without what it takes or with what it does not is 400 INVALID_QUERY." +
		" state accepts open, answered or all. all is the default and includes resolved asks. last_reply is " +
		"the newest comment on the ask, or null if it has no replies. Dispatch batches thread and answer " +
		"reads across the returned rows. Without thread=1, the unpaged list omits thread. A nonempty thread " +
		"value other than 1 returns 400 INVALID_ASK_THREAD. An empty thread value is the same as no value.",
	Handler:   (*server).listIssueAsks,
	Successor: successorIs(http.MethodGet, "/issues/{key}/asks"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, with its newest reply at the cut. ?thread=1 gives each thread as it stood at the cut. " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []issueAskRow{}, Params: issueAsksQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: askThreadPage{}},
			{Status: http.StatusOK, Body: askThreadHeadsPage{}, Narrowed: true},
			{Status: http.StatusOK, Body: []askWordsOmitted{}, Narrowed: true},
		},
	},
})
