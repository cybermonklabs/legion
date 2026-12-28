package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/held-reports", Caller: callerRule{Kind: callerBearer, Refusal: apicode.HeldForbidden},
		Sight:       sightOwn,
		Description: "Only a session reports its own held count and reason. A positive count requires record_unsaved, behind_undecided, undecided_input, output_unsaved or output_and_messages; count=0 clears both. output_unsaved reports blocked session output alone, and output_and_messages that output while deliveries are held too; neither is ever an attempt's delivery status. The count is the number of distinct held delivery identities, the undecided input included, except under output_unsaved, where it is the handovers with blocked unsealed output; it is not a count of undelivered Sends. When output drains, only its contribution is removed and the remaining hold reason and count are reported. Answers the session's held_count and held_reason. A report that changes the count or the reason appends session_held.updated, owned by the session and never notifying, which an open live view redraws its session line on; one that changes neither appends nothing. Both agents reads replay this state beside the listener's session state. Another session is 403 HELD_FORBIDDEN and changes nothing. Where a project the session belongs to records proven sessions, an unproven credential is 403 HELD_NOT_PROVEN and changes nothing, including on a clear. Elsewhere the pane's existing credential may name its own session without proving it. Held metadata decides no delivery or recovery action. An invalid count or reason is 400 HELD_INPUT.",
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
