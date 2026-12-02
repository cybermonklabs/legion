package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/artifacts/{slug}/versions",
	Caller:      callerRule{Kind: callerSignedIn},
	Description: "Name the current version of a project document, by slug or unambiguous filename.",
	Handler:     (*server).createNamedVersion,
	Successor:   deletedFor(http.MethodPost, "/artifacts/{id}/versions"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.Version{}, Request: createVersionInput{},
	},
})
