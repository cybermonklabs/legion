package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/held-reports", Auth: authBearer,
		Description: "Only a session reports its own held count and reason. A positive count requires record_unsaved or behind_undecided; count=0 clears both. Answers the session's held_count and held_reason. Both agents reads replay this state beside the listener's session state. Another session is 403 HELD_FORBIDDEN and changes nothing. Where a project the session belongs to records proven sessions, an unproven credential is 403 HELD_NOT_PROVEN and changes nothing, including on a clear. Elsewhere the pane's existing credential may name its own session without proving it. An invalid count or reason is 400 HELD_INPUT.",
		Handler:     s.recordSessionHeld,
		Resource:    "held-reports", Kind: kindCollection,
		Body:      requestBody{Kind: bodyJSON, Type: sessionHeldInput{}},
		Shape:     routeShape{Status: http.StatusOK, Response: sessionHeldResponse{}},
		Scope:     scopeSession,
		NoCommand: "The bridge reports its own held backlog.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal,
			{Condition: apicode.HeldNotTheSession, Code: apicode.HeldForbidden},
			{Condition: apicode.HeldSessionUnproven, Code: apicode.HeldNotProven},
			{Condition: apicode.HeldInputInvalid, Code: apicode.HeldInput}},
	}
})
