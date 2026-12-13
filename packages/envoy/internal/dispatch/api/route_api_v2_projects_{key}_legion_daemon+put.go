package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/legion/daemon", Auth: authAny,
		Description: "Name the address of the Legion daemon this project's state is read from {state_url}: an absolute http(s) URL with a host, no path and no user, password, query or fragment, else 400 LEGION_SETTING_INPUT." +
			" The address is written typed: a PUT of an address the daemon's first good snapshot answer retired names it again." +
			legionDaemonOverride +
			" With NATS, a write can have Dispatch read the daemon whole. A PUT of the URL the setting names already, typed or retired, keeps the project's event cursor and every unrecorded event," +
			" and has Dispatch read that address once its reads allow: it joins a full read already held or in progress, and otherwise runs when the minute since the project's last read ends." +
			" Every other PUT, of another URL or of an address onto a project recorded from a snapshot among them," +
			" resets the project's event cursor, and the setting change wakes the intake to read when due, unless the next message or an in-progress read supplies the starting point first." +
			" The URL points Dispatch at a host and belongs to the deployment. A project-scoped credential gets 403 PROJECT_SCOPE_DEPLOYMENT, even for the named project." +
			" 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This write appends no event. The settings row records who created it and when it last changed.",
		Handler: s.putLegionSetting,
		Body:    requestBody{Kind: bodyJSON, Type: putLegionSettingInput{}},
		Shape:   routeShape{Status: http.StatusOK, Response: legion.Settings{}},
		// Which daemon a project's Legion state is read from is addressed under the project it
		// serves and does not belong to it: pointing Dispatch at a host is the deployment's
		// write, so a credential whose scope names one project is refused it by name, the
		// project its path names included.
		Scope:      scopeDeployment,
		OfINFRA979: true,
	}
})
