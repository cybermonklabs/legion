package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/deliveries", ProjectOf: projectPathMessage,
	Auth:        authAny,
	Sight:       SightPath,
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
