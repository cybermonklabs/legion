package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The row is served at /api/v2 alone, where the plugin calls it: no released client calls a /api/v1
// path of it, and /api/v1 is deprecated.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries/{attempt}/handoffs", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath,
		Description: "The accepting session records that it hands the attempt's Send to its host now, before it does. Under a " +
			"bearer credential, the session naming itself in actor: a cookie caller, another session and an attempt this session " +
			"did not accept are 403 ACCEPT_FORBIDDEN. Answers 200 the attempt and the message's stored body with handoff=recorded " +
			"and handed_over_at; a repeat keeps the first timestamp. A stored reply, host failure or withdrawal answers the " +
			"attempt as it stands with answered=true. Once its session is gone, an attempt whose handoff is recorded keeps its " +
			"state and its pending write receipt, never failed for want of a receipt, since the session may still hold the Send. " +
			"A missing message or attempt, including an attempt outside 1..2147483647, is 404 MESSAGE_NOT_FOUND.",
		Handler:  s.recordDeliveryHandoff,
		Resource: "handoffs", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession, IDs: v2MessageIDs(),
		NoCommand: "The plugin records its handoff of a Send it accepted.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, messageMissingRefusal,
			{Condition: apicode.HandoffNotTheAccepter, Code: apicode.AcceptForbidden}},
	}
})
