package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Auth: authAny,
		Sight: sightPath,
		Description: "Stop reading this project's Legion daemon; what was already read stays. 404 NOT_FOUND when the project names none, 400 INVALID_PROJECT for a key that is not a project key and 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This setting belongs to the deployment. A project-scoped credential gets 403 " +
			"PROJECT_SCOPE_DEPLOYMENT, even for the named project. This write appends no event.",
		Handler:    s.deleteLegionSetting,
		Refusals:   []apicode.Refusal{pathProjectMalformedRefusal, projectMissingRefusal, legionDaemonUnsetRefusal, bearerNamesNoSessionRefusal},
		Shape:      routeShape{Status: http.StatusNoContent},
		Scope:      scopeDeployment,
		OfINFRA979: true,
	}
})
