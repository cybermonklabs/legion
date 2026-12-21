package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/agents/{session_id}/messages"),
		Description: "A session's readable conversations, which need the person scope, the one that moved last first: a root " +
			"message targeted at the session or one of whose attempts was delivered to it, issue messages, role messages " +
			"it held and broadcast copies among them. Issue messages follow the project's access rules. Messages on no issue " +
			"follow the conversation's access rules. " + messageThreadText + " unread is whether the thread holds a reply " +
			"the caller has not read, and unread=true keeps only those. limit 1 to 200 (default 50) and offset. " +
			"A session with no readable conversation answers an empty page.",
		Handler:  s.listAgentMessagesV2,
		Resource: "messages", Kind: kindCollection, Key: "{id}",
		Query:       agentMessagesV2Query{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[agentMessageV2]{}},
		OAuthScopes: v2PersonScope,
		Refusals:    listRefusals(apicode.Refusal{Condition: apicode.SessionIDBlank, Code: apicode.MessageInput}),
	}
})
