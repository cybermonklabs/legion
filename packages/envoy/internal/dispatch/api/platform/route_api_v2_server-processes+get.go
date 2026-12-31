package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/server-processes", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightDeploymentForAPI,
		Read:  core.ReadNoHistory,
		Description: "The live server processes of this deployment, from the registry each process writes before it serves " +
			"and keeps live by a heartbeat: each process whose last heartbeat is within the registry's live window by the " +
			"database's clock, the earliest started first, as id, its instance id, and commit, the commit its binary was " +
			"stamped with (\"\" for an unstamped build). A process that stopped heartbeating leaves the list once its last " +
			"heartbeat is older than the live window, whether or not its row is deleted yet. The processes are on one page " +
			"unless the request names a limit (any of 1 or more) or an offset; {items, total, limit, offset}.",
		Handler:  (&Server{Server: s}).listServerProcesses,
		Resource: "server-processes", Kind: core.KindCollectionForAPI,
		Query:       serverProcessesQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[serverProcess]{}},
		List:        core.ListBoundsForAPI{Whole: true},
		Refusals:    core.ListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
