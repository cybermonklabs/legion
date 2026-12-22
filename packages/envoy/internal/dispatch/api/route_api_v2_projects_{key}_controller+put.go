package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/controller", Auth: authAny,
		Description: "Publish the Legion controller's session, or publish null to revoke it. " +
			"A string grants the controller P0. An object with id and p0_enabled states that permission explicitly. " +
			"Only this project's daemon can publish a non-null session. It must use its own broker credential with legion-status (403 ROLE_HOLDER_FORBIDDEN otherwise). " +
			"The daemon must send revision, an integer of at least 0. Revision 0 is valid only with a null session. " +
			"A missing or invalid daemon revision, or a missing or invalid session, is 400 INVALID_PROJECT. " +
			"A person, on a credential that holds the person scope, may also clear the session with null, and Dispatch ignores any revision a person sends. " +
			"A null from any other credential that may write this project is 403 ROLE_HOLDER_FORBIDDEN too. " +
			"The response gives the current session (or null) and written_at (the time it last changed, or null if it never changed). " +
			"Revision is the highest accepted daemon revision, or null before the first publication. " +
			"A lower revision or a different session at the same revision deliberately returns 200 with the current record and changes nothing. " +
			"At the same revision, only the same daemon intent can restore a session after a manual clear. " +
			"A session change records its time and appends a quiet project.controller_changed event." +
			" To publish a controller, the project's daemon must use its own broker token. The token must prove " +
			"legion-daemon:<KEY>, name the project, and hold legion-status.",
		Handler:   s.putProjectController,
		Body:      requestBody{Kind: bodyJSON, Type: projectControllerInput{}},
		Shape:     routeShape{Status: http.StatusOK, Response: projectControllerRecord{}},
		Scope:     scopeProject,
		ProjectOf: projectPathProject,
		Resource:  "controller", Kind: kindSingleton,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal, actingSessionMismatchRefusal,
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.ControllerClearNotTheDaemonOrAPerson, Code: apicode.RoleHolderForbidden},
		},
	}
})
