package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Retry delivering a targeted message: a new attempt in the mode delivery names, btw, aside or " +
			"steer (400 MESSAGE_INPUT otherwise). It has a key of its own, also while an earlier attempt waits, which is " +
			"settled failed once the new one delivered the message. A bearer names its session in actor. Answers 201 the " +
			"attempt as the relay settled it within a second, or pending. A message that targets nobody is 404 MESSAGE_NOT_FOUND, as is an id no message has.",
		Handler:  s.createMessageDeliveryV2,
		Resource: "deliveries", Kind: kindCollection, Key: "{attempt}",
		Body:  requestBody{Kind: bodyJSON, Type: createDeliveryInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: model.MessageDelivery{}},
		Scope: scopeProject, ProjectOf: projectPathMessage,
		IDs: v2MessageIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, messageMissingRefusal, messageInputRefusal, postDeletedRefusal,
		},
	}
})
