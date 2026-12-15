package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/legion/daemon", Auth: authAny,
		Read: readNoHistory,
		Description: "The typed address of the Legion daemon this project's state is read from, with the actor that first named it and when it was last written;" +
			" null when the project names none, and null for an address its daemon's first good snapshot answer retired, as for none." +
			legionDaemonOverride +
			" With NATS, Dispatch records the state events the daemon publishes, and reads its whole state only where the events cannot carry the state." +
			" No route lists every project's daemon: Dispatch serves one read across projects, and this is not it," +
			" so the Legion section of the Settings page reads each project's daemon separately," +
			" and learns from that one, GET /api/v2/legion/admission-blocks, of each project this answers null for whose daemon Dispatch reads all the same." +
			" 400 INVALID_PROJECT for a key that is not a project key, 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler: s.getLegionSetting,
		Shape: routeShape{
			Status: http.StatusOK, Response: legion.Settings{},
			// A project that names no address, or whose address retired, answers 200 and the JSON
			// literal `null` (settings_legion.go).
			Nullable: true,
		},
		OfINFRA979: true,
	}
})
