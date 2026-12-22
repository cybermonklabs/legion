package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The row is served at /api/v2 alone, where the plugin calls it: no released client calls a /api/v1
// path of it, and /api/v1 is deprecated.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries/{attempt}/handoff-clears", Auth: authBearer, Versions: onlyV2,
		Sight: sightPath,
		Description: "The accepting session clears its handoff record of the attempt, where its host refused the Send having " +
			"written nothing: handoff goes back to pending and handed_over_at to null, so that once its session is gone " +
			"the attempt fails unconfirmed for want of a receipt, as one never handed over does. A clear that finds a " +
			"pending receipt with no deadline sets one now; one that finds a deadline keeps it. Under a bearer " +
			"credential, the session naming itself in actor: a cookie caller, another session and an attempt this " +
			"session did not accept are 403 ACCEPT_FORBIDDEN. Answers 200 the attempt and the message's stored body. A " +
			"written or taken receipt, a stored reply, a host failure or a withdrawal answers the attempt as it stands, " +
			"its record kept, with answered=true where the attempt is settled; so does a repeat, and a clear of an " +
			"attempt with no handoff record. A missing message or attempt, including an attempt outside " +
			"1..2147483647, is 404 MESSAGE_NOT_FOUND.",
		Handler:  s.clearDeliveryHandoff,
		Resource: "handoff-clears", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: acceptedDelivery{}},
		Scope: scopeSession, IDs: v2MessageIDs(),
		NoCommand: "The plugin clears its handoff record of a Send its host refused unwritten.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, messageMissingRefusal,
			{Condition: apicode.HandoffNotTheAccepter, Code: apicode.AcceptForbidden}},
	}
})
