package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/events/_test/publish",
	Auth:    authAny,
	Description: "Test hook: {type, issue?, project?, payload, actor?} appends one event of type, any type of " +
		"DISPATCH_EVENT_TYPES, through the server's own event write, so the event log and the live feed carry it as " +
		"any event of that type, and answers {id, seq, type}. It takes exactly one owner, an issue or a project of " +
		"a kind the type's writers append it on, or neither for priority.updated, references.published and user_agent_state.updated; a " +
		"message.* event takes an issue or neither, never a project, and with neither its payload " +
		"addresses a session. It takes a payload that its type's contract reads (packages/contracts/schemas/" +
		"dispatch-event-payloads.schema.json); 400 EVENT_TYPE_INPUT, EVENT_OWNER_INPUT or EVENT_PAYLOAD_INPUT " +
		"otherwise, and 404 ISSUE_NOT_FOUND or PROJECT_NOT_FOUND for an owner no row holds. It changes no row but " +
		"the event, its owner's event bookkeeping and the event's display trees.",
	Handler:    (*server).publishTestEvent,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape: routeShape{
		Status: http.StatusOK, Response: publishTestEventAnswer{}, Request: publishTestEventInput{},
	},
})
