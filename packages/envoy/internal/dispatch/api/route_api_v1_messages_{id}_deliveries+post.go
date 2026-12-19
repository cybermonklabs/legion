package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/messages/{id}/deliveries",
	Auth:    authAny,
	Description: "Retry delivering a targeted message. If the call's context ends or the caller's document-work bound " +
		"expires before the attempt commits, no new attempt is stored and the response is 503 DOC_SERVICE_UNAVAILABLE; a slot " +
		"refusal retains 503 SERVICE_BUSY. After attempt commit, a recognized server bound instead returns 201 " +
		"with the stored attempt. An unsent attempt remains pending for the delivery sweep; interrupted " +
		"settlement finishes in the background.",
	Handler:    (*server).createDelivery,
	Successor:  successorIs(http.MethodPost, "/messages/{id}/deliveries"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "message", NotFound: apicode.MessageNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.MessageDelivery{}, Request: createDeliveryInput{},
	},
})
