package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/messages", ProjectOf: projectPathIssue,
	Auth: authAny,
	Description: "List an issue's message threads: every root message, oldest first, each with its deliveries and its replies. " + threadPageDescription(
		"A message thread is a root message and every message under it at any depth, and its row is the list's row with last_activity_at.",
		"?person=in keeps each thread with an entry a person wrote, and each thread whose root has no target; ?person=none keeps each thread whose root targets an agent, as role:<name> or session:<id>, and that holds no entry a person wrote. Neither value holds a thread whose root the Legion daemon of the issue's project wrote, the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its other entries, so each other thread is on the pages of exactly one of the two.") +
		" The default list is not paginated. Each root includes its delivery attempts and replies. Message " +
		"reads and events include reply_block when the reply names a block, as comment reads do.",
	Handler:   (*server).listIssueMessages,
	Successor: successorIs(http.MethodGet, "/issues/{key}/messages"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the message threads that existed then, each message with the text that it had at the cut. " + asOfDeletedMessageAtACut + " " + asOfThreadPageAtACut},
	Shape: routeShape{
		Status: http.StatusOK, Response: []messageRead{}, Params: issueMessagesQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: messageThreadPage{}}},
	},
	// A post gives no ask's wording: a comment gives only the id of the ask whose thread holds it,
	// and the text of the block that a reply names, a part of an ask too, is left out at every cut.
	AbsentFields: slices.Concat(asof.MessageFields("/*/message"), asof.MessageFields("/*/replies/*")),
})
