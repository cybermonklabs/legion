package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Auth: authAny,
		Description: "Stop reading this project's Legion daemon; what was already read stays. A bearer names its session in actor. A non-JSON body or invalid actor is ignored and logged with the caller. 404 NOT_FOUND when the project names none, 400 INVALID_PROJECT for a key that is not a project key and 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This setting belongs to the deployment. A project-scoped credential gets 403 " +
			"PROJECT_SCOPE_DEPLOYMENT, even for the named project. This write appends no event.",
		Handler:    s.deleteLegionSetting,
		Body:       requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:      routeShape{Status: http.StatusNoContent},
		Scope:      scopeDeployment,
		OfINFRA979: true,
	}
})
