package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var sessionAnswersWindowRefusal = apicode.Refusal{Condition: apicode.SessionAnswersWindowInvalid, Code: apicode.InvalidQuery}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/answers", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly, OwnerRules: []ownerrule.Rule{store.OwnerReadsSessionAnswers},
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/agents/{session_id}/answers"), sessionAnswersAtACut("from")),
		Description: "What people wrote that Dispatch addressed to one session, newest first by at, then by id: " +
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
			"by the reason that addressed it. It never lists an agent's or the system's words. from and to window " +
			"at, RFC3339, from inclusive and to exclusive: from defaults to 72 " +
			"hours ago, and one older than 7 days or in the future is 400 INVALID_QUERY, as is a to not after from. " +
			"limit 1 to 200 (default 50) and offset page the window; max_chars (1 to 100000) then stops the page " +
			"after the item whose words take the running sum past it, counting the UTF-16 units of text and of " +
			"dispatch_words, while total counts every item in the window. " +
			"command_outcomes=true also includes failed accepted commands with a recorded outcome or a recognized stopped receipt. " +
			"Without it, an accepted command whose attempt failed is left out unless its message reached the session another way. " +
			"Each item that the session's own attempt reached, sent or queued to the session or, with command_outcomes, a failed accepted " +
			"command, or that its own write's delivery to the session lists until that delivery's receipt, comes marked targeted. to is null " +
			"where the request names none. A session_id that is not a session id is 400 " +
			"INVALID_SESSION_ID; a session Dispatch holds nothing for answers an empty page. " +
			"This route returns full pages and takes no after cursor. " + sessionAnswersReadAccess,
		Handler:  (&Server{Server: s}).listSessionAnswersV2,
		Resource: "answers", Kind: routing.KindCollection, TimeFields: []string{"at"},
		Query: sessionAnswersV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: sessionAnswersV2{},
			NoETag: "This read has no conditional read, since the server would run the same query for a 304, " +
				"and its window's from defaults to 72 hours before the time of the read, the clock's or the cut " +
				"(sessionAnswersWindow, listSessionAnswersV2).",
		},
		AbsentFields: asof.SessionAnswersFields(),
		Refusals:     core.ListRefusals(core.SessionIDMalformedRefusal, core.ActingSessionMismatchRefusal, sessionAnswersWindowRefusal),
	}
})
