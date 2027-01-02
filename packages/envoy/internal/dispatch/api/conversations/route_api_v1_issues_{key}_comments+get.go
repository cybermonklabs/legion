package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/comments", Ended: routing.EndedV1,
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "List an issue's comments; ?artifact= scopes to a document. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304. A comment's author carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it. " + core.ThreadPageDescription(
		"A comment thread is a comment with no reply_to and no ask_id, and each comment whose reply_to names it; its row is {comment, replies, last_activity_at}, the replies oldest first, each shaped as the list shapes it. A comment with an ask_id is an entry of its ask's thread on GET /api/v1/issues/{key}/asks, and of no comment thread.",
		"?person=in keeps each thread with an entry a person wrote or that names a person, and each thread on text, whoever wrote it: its first comment has an anchor, or one of its comments is a reply that stores a quote. It also keeps each thread whose first comment was a message (moved is true) that a session wrote to nobody, whatever mention an edit added, or is one that an agent wrote for the issue's people (note is true). ?person=none keeps each other thread. Neither value holds a thread whose first comment has no anchor and was written by the Legion daemon of the issue's project, the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its other comments, so each other thread is on the pages of exactly one of the two. With ?order=activity, ?artifact= keeps each thread whose first comment is anchored in that document, with all its replies, and the page's ETag hashes every parameter of the request, If-None-Match answering 304 as for the list."),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listComments(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/comments").ThreadsAt("/issues/{key}/comment-threads"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: core.AsOfCommentListAtACut + " " + core.AsOfThreadPageAtACut},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []displaymodel.ShapedComment{}, Params: issueCommentsQuery{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: conversationkit.CommentThreadPage{}}},
	},
	AbsentFields: asof.CommentFields("/*"),
})
