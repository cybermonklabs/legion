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
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Retry delivering a targeted message delivery: btw, aside or steer (400 MESSAGE_INPUT otherwise); a " +
			"bearer names its session in actor. It resumes the attempt a stopped send left owed in the same mode, carrying " +
			"that attempt's urgency. An attempt owed in another mode is failed, whether or not its send went out, and the " +
			"retry opens an attempt of its own, carrying none, as it does when none is owed. Answers 201 the attempt as the relay settled it within a second, " +
			"or pending. For a message to an agent that the caller may not see, it answers the first attempt as it was stored " +
			"and write_recipients with known false and no item, whatever becomes of the new one. A message that targets nobody is 404 MESSAGE_NOT_FOUND, as is an id no message has.",
		Going:    goingapi.Declared{Row: "Retry delivering", Words: map[string]string{"delivery": "delivery"}, Example: "deliver that message again"},
		Handler:  (&Server{Server: s}).createMessageDeliveryV2,
		Resource: "deliveries", Kind: routing.KindCollection, Key: "{attempt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createDeliveryInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.MessageDelivery{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathMessage,
		IDs: v2MessageIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, conversationkit.MessageMissingRefusal, conversationkit.MessageInputRefusal, core.PostDeletedRefusal,
		},
	}
})
