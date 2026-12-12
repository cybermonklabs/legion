package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/comments",
	Auth:    authAny,
	Description: "List an issue's comments; ?artifact= scopes to a document. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304. A comment's author carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it. " + threadPageDescription(
		"A comment thread is a comment with no reply_to and no ask_id, and each comment whose reply_to names it; its row is {comment, replies, last_activity_at}, the replies oldest first, each shaped as the list shapes it. A comment with an ask_id is an entry of its ask's thread on GET /api/v1/issues/{key}/asks, and of no comment thread.",
		"?person=in keeps each thread with an entry a person wrote, and each thread on text, whoever wrote it: its first comment has an anchor, or one of its comments is a reply that stores a quote; the route takes no other person value. With ?order=activity, ?artifact= keeps each thread whose first comment is anchored in that document, with all its replies, and the page's ETag hashes every parameter of the request, If-None-Match answering 304 as for the list. ?replies=heads, absent by default and taking ?order=activity, answers the page as CommentThreadHeadsPage: each reply that quotes and whose parent's record is on no text (a thread is on text where its first comment is anchored or quotes, and a reply that quotes begins a record on text) is whole, and every other is CommentHead, its id, issue_key, author, reply_to, answers, ask_id, created_at and deleted_at with none of its words and words_omitted: true; another value, a repeat, or the option without the page is 400 INVALID_QUERY."),
	Handler:   (*server).listComments,
	Successor: successorIs(http.MethodGet, "/issues/{key}/comments"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfCommentListAtACut + " " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []shapedComment{}, Params: issueCommentsQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: commentThreadPage{}},
			{Status: http.StatusOK, Body: commentThreadHeadsPage{}, Narrowed: true},
		},
	},
})
