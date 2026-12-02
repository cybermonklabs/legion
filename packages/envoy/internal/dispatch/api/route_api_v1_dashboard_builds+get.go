package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/dashboard/builds",
	Caller:      callerRule{Kind: callerSignedIn},
	Description: "Which dashboard builds are served: {serving, live}, serving the entry chunk (/assets/index-*.js) of the build this process serves (empty when none), live the distinct entry chunks of the builds every live server process serves, sorted. A tab offers its reload notice only when live holds exactly one entry and it is not the tab's own.",
	Handler:     (*server).getDashboardBuilds,
	Successor:   successorIs(http.MethodGet, "/dashboard-builds"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: dashboardBuilds{}},
})
