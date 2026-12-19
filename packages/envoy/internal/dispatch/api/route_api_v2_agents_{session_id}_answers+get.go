package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/answers", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/agents/{session_id}/answers"), "At a cut the window counts from the cut: "+
			"from defaults to 72 hours before the cut, a from more than 7 days before the cut is 400 INVALID_QUERY, "+
			"and a from after the cut answers an empty page. Each item has its words at the cut. "+
			"An event in the window counts as outbox delivery to the session only if published_at is at or before the cut. "+
			"If a qualifying event names the session's topic but has no such publication time, the records at the cut give "+
			"neither the page's items nor its total, and the read is 400 "+contracts.DispatchAsOfNotServed+".", "to"),
		Description: "What people wrote that Dispatch delivered to one session, newest first by at, then by id: " +
			"each ask's current answer (replaced when it changed an earlier answer), each comment at its current body " +
			"(edited_at when edited; a resolved comment stays), each message at its current body (edited_at when " +
			"edited), a deleted comment or message in its place with deleted_at and deleted_by and an empty text, " +
			"and each ask a person declined to answer, once however it arrived, each naming " +
			"its words (text, " +
			"and on declined_your_ask alone dispatch_words, the sentences Dispatch wrote for the asking agent)" +
			". A " +
			"session owns an ask when it wrote the ask or follows it, and only an owner is told that an ask is its " +
			"own: answered_your_ask, declined_your_ask and replied_on_your_ask (which outranks mentioned_you) for an " +
			"owner, answered_an_ask and declined_an_ask for any other session, which reads a reply in an ask's thread " +
			"by the reason that delivered it. It never lists an agent's or the system's words. from and to window " +
			"at, RFC3339, from inclusive and to exclusive: from defaults to 72 " +
			"hours ago, and one older than 7 days or in the future is 400 INVALID_QUERY, as is a to not after from. " +
			"limit 1 to 200 (default 50) and offset page the window; max_chars (1 to 100000) then stops the page " +
			"after the item whose words take the running sum past it, counting the UTF-16 units of text and of " +
			"dispatch_words, while total counts every item in the window. " +
			"command_outcomes=true also includes failed accepted commands with a recorded outcome or a recognized stopped receipt. " +
			"Without it, an accepted command whose attempt failed is left out unless its message reached the session another way. to is null where the request names none. A session_id that is not a session id is 400 " +
			"INVALID_SESSION_ID; a session Dispatch holds nothing for answers an empty page. Not an authorization " +
			"boundary: a person may read any session's list.",
		Handler:  s.listSessionAnswersV2,
		Resource: "answers", Kind: kindCollection, TimeFields: []string{"at"},
		Query: sessionAnswersV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: sessionAnswersV2{},
			NoETag: "This read has no conditional read, since the server would run the same query for a 304, " +
				"and its window's from defaults to 72 hours before the clock " +
				"(sessionAnswersWindow, listSessionAnswersV2).",
		},
		Refusals: listRefusals(sessionIDMalformedRefusal),
	}
})
