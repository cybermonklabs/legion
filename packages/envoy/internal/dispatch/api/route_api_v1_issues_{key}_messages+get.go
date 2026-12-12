package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/messages",
	Auth:    authAny,
	Description: "List an issue's message threads: every root message, oldest first, each with its deliveries and its replies. " + threadPageDescription(
		"A message thread is a root message and every message under it at any depth, and its row is the list's row with last_activity_at.",
		"?person=in keeps each thread with an entry a person wrote, and each thread whose root has no target; ?person=none keeps each thread whose root targets an agent, as role:<name> or session:<id>, and that holds no entry a person wrote. Neither value holds a thread whose root the Legion daemon of the issue's project wrote, the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its other entries, so each other thread is on the pages of exactly one of the two. ?replies=heads, absent by default and taking ?order=activity, answers the page as MessageThreadHeadsPage: each reply that quotes and whose parent's record is on no text (a root is on no text, and a reply that quotes begins a record on text) is whole, and every other is MessageHead, its id, issue_key, author, in_reply_to, created_at and deleted_at with none of its words and words_omitted: true; another value, a repeat, or the option without the page is 400 INVALID_QUERY.") +
		" ?outline=true, absent by default, answers the list's rows, unpaged and in its order, of the threads an issue's outline draws: each thread with an entry a person wrote whose root the issue project's Legion daemon did not write, which is ?person=in's threads less each thread no person wrote in. It takes no ?order=activity; another value, a repeat, or the option with a page is 400 INVALID_QUERY." +
		" The default list is not paginated. Each root includes its delivery attempts and replies. Message " +
		"reads and events include reply_block when the reply names a block, as comment reads do.",
	Handler:   (*server).listIssueMessages,
	Successor: successorIs(http.MethodGet, "/issues/{key}/messages"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the message threads that existed then, each message with the text that it had at the cut. " + asOfDeletedMessageAtACut + " " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []messageRead{}, Params: issueMessagesQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: messageThreadPage{}},
			{Status: http.StatusOK, Body: messageThreadHeadsPage{}, Narrowed: true},
		},
	},
})
