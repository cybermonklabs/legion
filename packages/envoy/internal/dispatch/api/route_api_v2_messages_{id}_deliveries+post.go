package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Retry delivering a targeted message delivery: btw, aside or steer (400 MESSAGE_INPUT otherwise); a " +
			"bearer names its session in actor. It resumes the attempt a stopped send left owed, carrying that attempt's " +
			"urgency: in the same mode, or in any mode where no session had been resolved for it. An owed attempt already " +
			"resolved to a session in another mode is failed, whether or not its send went out, and the retry opens an " +
			"attempt of its own, carrying none, as it " +
			"does when none is owed. Answers 201 the attempt as the relay settled it within a second, " +
			"or pending. A message that targets nobody is 404 MESSAGE_NOT_FOUND, as is an id no message has.",
		Handler:  (&server{Server: s}).createMessageDeliveryV2,
		Resource: "deliveries", Kind: routing.KindCollection, Key: "{attempt}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createDeliveryInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.MessageDelivery{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathMessage,
		IDs: v2MessageIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.MessageMissingRefusal, core.MessageInputRefusal, core.PostDeletedRefusal,
		},
	}
})
