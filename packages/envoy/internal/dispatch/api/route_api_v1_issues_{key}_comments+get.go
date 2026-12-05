package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/comments",
	Auth:    authAny,
	Description: "List an issue's comments; ?artifact= scopes to a document. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304. A comment's author carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it. With ?node_anchor=true each comment of the list or of the page whose anchor names a node or a block carries node_anchor {node {kind, id, state}, quote, occurrence, orphaned}, and the ETag hashes the parameter and the node each comment is anchored on with that node's state, so a write of the state, which writes no comment, moves it too. " + threadPageDescription(
		"A comment thread is a comment with no reply_to and no ask_id, and each comment whose reply_to names it; its row is {comment, replies, last_activity_at}, the replies oldest first, each shaped as the list shapes it. A comment with an ask_id is an entry of its ask's thread on GET /api/v1/issues/{key}/asks, and of no comment thread.",
		"?person=in keeps each thread with an entry a person wrote, and each thread on text, whoever wrote it: its first comment has an anchor in a document or on a node (node_anchor), or one of its comments is a reply that stores a quote; the route takes no other person value. With ?order=activity, ?artifact= keeps each thread whose first comment is anchored in that document, with all its replies, and the page's ETag hashes every parameter of the request, If-None-Match answering 304 as for the list."),
	Handler:   (*server).listComments,
	Successor: successorIs(http.MethodGet, "/issues/{key}/comments"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfCommentListAtACut + " " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []nodeAnchoredComment{}, Params: issueCommentsQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: commentThreadPage{}}},
	},
})
