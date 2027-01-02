package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/comments", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
		Description: "A session's conversations, which need the person scope, the one that moved last first: every root " +
			"post to the session - its direct posts, broadcast copies among them, each comment that mentions " +
			"session:<id>, with or without an attempt, and each comment one of whose attempts reached the session. Each " +
			"row is the root post's own fields at top level with its attempts, replies, oldest first, unread, whether " +
			"the conversation holds a reply the reader has not read, and send_request_key, the request key of the " +
			"person's own Send, to that person alone. unread=true keeps the unread conversations; limit 1 to 200 " +
			"(default 50) and offset. An issue's or a document's comment is listed under its own project's read rule, and a " +
			"direct post under the rule of its conversation's parties. A limited member gets every conversation of their own agents, and of somebody else's agent that works in a project of theirs the ones that they wrote in. " +
			"While a project is private, a session whose conversation the caller may not read answers an empty page.",
		Handler:  (&Server{Server: s}).ListAgentComments,
		Resource: "comments", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:    agentCommentsQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[agentCommentRow]{}},
		Refusals: core.ListRefusals(core.SessionIDMalformedRefusal),
	}
})
