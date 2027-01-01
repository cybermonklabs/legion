package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/transcript", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, RefuseReadOnly: true},
		Description: fmt.Sprintf("One page of a session's conversation, its frames oldest first, as the running session itself gives it: "+
			"the page that ends before a place in the conversation. before, which is required, is the cursor of that place. The "+
			"newest part of the conversation and the first cursor come from the live view, the agent view of /ws/live: the "+
			"earlier of its replay event is the before of the first page, and the earlier of each page is the before of the next "+
			"page back. A page without earlier holds the start of the conversation. "+
			"before=%[1]s asks whether the session serves pages and reads no turn: such an answer has an empty frames array. "+
			"A cursor that the session gave for a picture is answered with one piece of the picture's bytes in image, the cursor "+
			"of its next piece, and an empty frames array. A valid page is relayed unchanged, and supported is absent unless the "+
			"session sent it. A probe that sends the request header %[2]s: true is answered 200 with an empty frames array and "+
			"supported:false where the session's reply is missing, late or invalid. Such a reply is 409 AGENT_HISTORY_NO_ANSWER on "+
			"a probe without that header and on a read of any other cursor; a session that has ended sends none. "+
			"A session whose turns the caller may not read answers like one that sends no reply, also where the caller's access ended during the wait. "+
			"A session_id that is no UUID and a before that is empty or not UTF-8 are 400 INVALID_INPUT, and a before longer than %[3]d bytes is 400 "+
			"CAP_EXCEEDED. Where the deployment has no relay to its sessions, or the relay fails, the answer is 503 STREAM_UNAVAILABLE. "+
			"Dispatch does not store or cache the page. Like the live view, this route does not accept read-only credentials. "+
			"It takes the place of GET /api/v2/agents/{session_id}/stream/history and answers the same query with the same page.",
			contracts.AgentStreamHistoryProbe, contracts.DispatchAgentHistoryProbeHeader, contracts.AgentStreamHistoryCursorBytes),
		Handler:  (&Server{Server: s}).getAgentTranscript,
		Resource: "transcript", Kind: routing.KindSingleton,
		Query: agentStreamHistoryQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: agentStreamHistoryResponse{},
			NoETag: "Each read relays a request to the live session, which a 304 would send as well, " +
				"and Dispatch keeps nothing of the page it relays, so no cache may keep it either " +
				"(private, no-store, relayHistoryPage).",
		},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			core.ValuePastBoundRefusal,
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.HistoryUnanswered, Code: apicode.AgentHistoryNoAnswer},
			{Condition: apicode.HistoryUnavailable, Code: apicode.StreamUnavailable},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
