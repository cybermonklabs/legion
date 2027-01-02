package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Read:  s.DeclaredRead("GET /api/v1/agents/{session_id}/messages"),
		Description: "A session's conversations, which need the person scope, the one that moved last first: a root " +
			"message targeted at the session or one of whose attempts was delivered to it, issue messages, role messages " +
			"it held and broadcast copies among them. Issue messages are listed only when the caller may read the issue's " +
			"project. A limited member gets every conversation of their own agents, and of somebody else's agent that works in a project of theirs the ones that they wrote in. " +
			"While a project is private, a session whose conversation the caller may not read answers an empty page. " +
			MessageThreadText + " unread is whether the thread holds a reply the caller has not read, " +
			"and unread=true keeps only those. limit 1 to 200 (default 50) and offset. " +
			"A session with no readable conversation answers an empty page.",
		Handler:  (&Server{Server: s}).listAgentMessagesV2,
		Resource: "messages", Kind: routing.KindCollection, Key: "{id}",
		Query:    agentMessagesV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[agentMessageV2]{}},
		Refusals: core.ListRefusals(apicode.Refusal{Condition: apicode.SessionIDBlank, Code: apicode.MessageInput}),
	}
})
