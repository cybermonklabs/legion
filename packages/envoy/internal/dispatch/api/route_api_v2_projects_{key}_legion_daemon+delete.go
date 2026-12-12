package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Auth: authAny,
		Description: "Forget this project's Legion daemon: an address, typed or retired, or a cursor that follows the bus (recorded from a snapshot, or still owing its starting read). What was already read stays." +
			" The project's event cursor follows no daemon from then on, so the board answers 404 LEGION_NOT_CONFIGURED" +
			" until the daemon's next state message makes a starting read and records the project again, with no write." +
			" 404 NOT_FOUND when there is nothing to forget: no address and no cursor that follows the bus." +
			legionDaemonOverride +
			" 400 INVALID_PROJECT for a key that is not a project key and 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This setting belongs to the deployment. A project-scoped credential gets 403 PROJECT_SCOPE_DEPLOYMENT, even for the named project." +
			" This write appends no event.",
		Handler:    s.deleteLegionSetting,
		Shape:      routeShape{Status: http.StatusNoContent},
		Scope:      scopeDeployment,
		OfINFRA979: true,
	}
})
