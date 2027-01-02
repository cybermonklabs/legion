package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/messages", Ended: routing.EndedV1,
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "List an issue's message threads: every root message, oldest first, each with its deliveries and its replies. It holds a post that was a message, a post to a recipient that came through a message route, and a person's comment on the issue that names one recipient alone, with a delivery; every other comment is on GET /api/v1/issues/{key}/comments alone. " + core.ThreadPageDescription(
		"A message thread is a root message and every message under it at any depth, and its row is the list's row with last_activity_at.",
		"?person=in keeps each thread with an entry a person wrote, and each thread whose root has no target; ?person=none keeps each thread whose root targets an agent, as role:<name> or session:<id>, and that holds no entry a person wrote. Neither value holds a thread whose root the Legion daemon of the issue's project wrote, the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its other entries, so each other thread is on the pages of exactly one of the two.") +
		" The default list is not paginated. Each root includes its delivery attempts and replies. Message " +
		"reads and events include reply_block when the reply names a block, as comment reads do.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listIssueMessages(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/messages").ThreadsAt("/issues/{key}/message-threads"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the message threads that existed then, each message with the text that it had at the cut. " + asOfDeletedMessageAtACut + " " + core.AsOfThreadPageAtACut},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []messageRead{}, Params: issueMessagesQuery{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: messageThreadPage{}}},
	},
	AbsentFields: slices.Concat(asof.MessageFields("/*/message"), asof.MessageFields("/*/replies/*")),
})
