package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Retry delivering a targeted message; answers 201 with the attempt as the relay settled it within a second, or pending. For a message to an agent that the caller may not see, it answers the first attempt as it was stored and write_recipients with known false and no item, whatever becomes of the new one.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).createDelivery(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPost, "/messages/{id}/deliveries"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.MessageDelivery{}, Request: createDeliveryInput{},
	},
})
