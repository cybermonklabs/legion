package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Retry delivering a targeted message; answers 201 with the attempt as the relay settled it within a second, or pending.",
	Handler:     (*server).createDelivery,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPost, "/messages/{id}/deliveries"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.MessageDelivery{}, Request: createDeliveryInput{},
	},
})
