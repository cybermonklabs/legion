package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Retry delivering a targeted message; answers 201 with the attempt as the relay settled it within a second, or pending.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).createDelivery(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPost, "/messages/{id}/deliveries"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: model.MessageDelivery{}, Request: createDeliveryInput{},
	},
})
