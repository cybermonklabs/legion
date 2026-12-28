package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries/{attempt}/held-reports", Caller: callerRule{Kind: callerBearer, Refusal: apicode.HeldForbidden},
		Sight:       sightPath,
		Description: "Only the attempt's own session reports or clears its held state. held=true requires reason record_unsaved, behind_undecided, undecided_input or awaiting_take: undecided_input for the input the session has not confirmed itself, and awaiting_take for an attempt that waits behind no undecided input and no unsaved record, only for its own take or the save of its row, such as one queued behind its session's running turn. held=false clears the reason and timestamp. A nonempty reason outside those four words, including the session-only output_unsaved and output_and_messages, is refused even on a clear. Answers the attempt and stored body without changing its delivery outcome or receipt evidence. Another session is 403 HELD_FORBIDDEN and changes nothing. Where the message's issue or a project the session belongs to records proven sessions, an unproven credential is 403 HELD_NOT_PROVEN and changes nothing, including on a clear. Elsewhere the pane's existing credential may name its own session without proving it. Invalid held input is 400 HELD_INPUT; a missing message or attempt is 404 MESSAGE_NOT_FOUND.",
		Handler:     s.recordDeliveryHeld,
		Resource:    "held-reports", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: deliveryHeldInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession, IDs: v2MessageIDs(),
		NoCommand: "The bridge reports the attempt it holds.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, messageMissingRefusal,
			{Condition: apicode.HeldNotTheSession, Code: apicode.HeldForbidden},
			{Condition: apicode.HeldSessionUnproven, Code: apicode.HeldNotProven},
			{Condition: apicode.HeldInputInvalid, Code: apicode.HeldInput}},
	}
})
