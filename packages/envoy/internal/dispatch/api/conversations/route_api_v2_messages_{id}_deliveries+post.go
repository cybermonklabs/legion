package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Retry delivering", Words: map[string]string{"delivery": "delivery"}, Example: "deliver that message again"},

		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Retry delivering a targeted message: a new attempt in the mode delivery names, btw, aside or " +
			"steer (400 MESSAGE_INPUT otherwise). It has a key of its own, also while an earlier attempt waits, which is " +
			"settled failed once the new one delivered the message. A bearer names its session in actor. Answers 201 the " +
			"attempt as the relay settled it within a second, or pending." +
			" For a message to an agent that the caller may not see, it answers the first attempt as it was stored and write_recipients with known false and no item, whatever becomes of the new one." +
			" A message that targets nobody is 404 MESSAGE_NOT_FOUND, as is an id no message has.",
		Handler:  (&Server{Server: s}).createMessageDeliveryV2,
		Resource: "deliveries", Kind: routing.KindCollection, Key: "{attempt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createDeliveryInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.MessageDelivery{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathMessage,
		IDs: v2MessageIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, conversationkit.MessageInputRefusal, core.PostDeletedRefusal, directThreadOutsideRefusal,
		},
	}
})
