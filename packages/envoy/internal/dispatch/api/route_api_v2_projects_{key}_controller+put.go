package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/controller", Auth: authAny,
		Description: "Publish the project's Legion controller as {session}, or pass an explicit null to clear it. Publication requires this project's daemon's own broker credential with legion-status (403 ROLE_HOLDER_FORBIDDEN otherwise). Any credential that may write this project may clear it. An omitted or invalid session is 400 INVALID_PROJECT. A change records its time and appends a quiet project.controller_changed event.",
		Handler:     s.putProjectController,
		Body:        requestBody{Kind: bodyJSON, Type: projectControllerInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: projectControllerRecord{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathProject,
		Resource:    "controller", Kind: kindSingleton,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal, actingSessionMismatchRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
		},
	}
})
