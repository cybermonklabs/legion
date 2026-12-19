package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/server-processes", Caller: callerRule{Kind: callerSignedIn},
		// The deployment's process registry, which holds no project's row.
		Sight: sightDeployment,
		Read:  readNoHistory, // Reads the live rows of server_processes (processes.Live).
		Description: "The live server processes of this deployment, from the registry each process writes before it serves " +
			"and keeps live by a heartbeat: each process whose last heartbeat is within the registry's live window by the " +
			"database's clock, the earliest started first, as id, its instance id, and commit, the commit its binary was " +
			"stamped with (\"\" for an unstamped build). A process that stopped heartbeating leaves the list once its last " +
			"heartbeat is older than the live window, whether or not its row is deleted yet. The processes are on one page " +
			"unless the request names a limit (any of 1 or more) or an offset; {items, total, limit, offset}.",
		Handler:  s.listServerProcesses,
		Resource: "server-processes", Kind: kindCollection,
		Query:    serverProcessesQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[serverProcess]{}},
		List:     listBounds{Whole: true},
		Refusals: listRefusals(),
	}
})
