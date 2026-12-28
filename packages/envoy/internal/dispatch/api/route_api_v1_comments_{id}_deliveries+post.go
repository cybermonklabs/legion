package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/{id}/deliveries",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Retry a comment mention delivery; target is required when it has multiple mentions; answers 201 with the attempt as the relay settled it within a second, or pending.",
	Handler:     (*server).createCommentDelivery,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPost, "/comments/{id}/deliveries"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.CommentNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.CommentDelivery{}, Request: createCommentDeliveryInput{},
	},
})
