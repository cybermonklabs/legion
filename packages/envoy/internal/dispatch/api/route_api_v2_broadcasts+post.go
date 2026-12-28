package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/broadcasts", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight: sightFiltered,
		Description: "Send one message to many sessions, which needs the person scope: one " +
			"targeted message per recipient under a shared broadcast, answered 201 once it is committed while each " +
			"recipient's delivery runs behind the answer. A selected session the Envoy listener knows and that is not " +
			"running is a recipient like any other, its copy stored for it; one " +
			"the listener knows nothing about, or one that does not advertise the mode, is " +
			"excluded and named in excluded, never switched to another mode, and a send " +
			"none of whose sessions can take it is 400 BROADCAST_EMPTY. A repeat under its Idempotency-Key answers 201 the " +
			"broadcast the key made, every recipient's attempts as they stand and the first answer's exclusions. 400 " +
			"BROADCAST_INPUT, INVALID_MESSAGE, CAP_EXCEEDED or DECISION_BLOCK_IN_BODY for a send it refuses, 503 " +
			"ENVOY_UNAVAILABLE without a listener." + hiddenSenderText,
		Handler:  s.createBroadcastV2,
		Resource: "broadcasts", Kind: kindCollection, Key: "{id}",
		Body:   requestBody{Kind: bodyJSON, Type: createBroadcastV2Input{}},
		Shape:  routeShape{Status: http.StatusCreated, Response: broadcastCreated{}},
		Scope:  scopeDeployment,
		Replay: replayRecovered(s, s.replayBroadcast),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, messageInvalidRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal,
			envoyUnreachableRefusal,
			sessionOutsideProjectRefusal,
			{Condition: apicode.BroadcastInputInvalid, Code: apicode.BroadcastInput},
			{Condition: apicode.BroadcastReachesNobody, Code: apicode.BroadcastEmpty},
			{Condition: apicode.SenderProjectHidden, Code: apicode.SessionProjectHidden},
		},
	}
})
