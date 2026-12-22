package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-platform holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-platform",
	"DELETE /api/v1/writes/_test/conflicts/{id}",
	"DELETE /api/v2/_test/writes/conflicts/{id}",
	"GET /api/v1/server-processes",
	"GET /api/v1/writes/_test/attempts",
	"GET /api/v2/_test/writes/attempts",
	"GET /api/v2/dashboard-builds",
	"GET /api/v2/events",
	"GET /api/v2/limit-set",
	"GET /api/v2/server-processes",
	"GET /api/v2/source-maps/{file}",
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/writes/_test/conflicts",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v2/_test/live/disconnect",
	"POST /api/v2/_test/live/rotate",
	"POST /api/v2/_test/writes/conflicts",
	"POST /api/v2/_test/writes/slow",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	// A deployment reads the map from dashboard_assets through the router's asset store; the
	// drive's store is a fake that holds its map in memory.
	"GET /api/v2/source-maps/{file}": {
		target:     "/api/v2/source-maps/" + driveSourceMap,
		fromMemory: "the drive's store of the dashboard builds' files is a fake that holds its one map in memory",
	},
})

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/writes/_test/attempts": {target: "/api/v1/writes/_test/attempts?method=POST&path=/api/v1/issues", fromMemory: testHookRead},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/_test/writes/attempts": {from: "GET /api/v1/writes/_test/attempts", target: "/api/v2/_test/writes/attempts?method=POST&path=/api/v1/issues"},
	"GET /api/v2/dashboard-builds":      {from: "GET /api/v1/dashboard/builds", target: "/api/v2/dashboard-builds"},
	"GET /api/v2/events":                {from: "GET /api/v1/events/log", target: "/api/v2/events?after=0"},
	"GET /api/v2/limit-set":             {from: "GET /api/v1/limits", target: "/api/v2/limit-set"},
})

var _ = AddReadRowDrives(driveAtBothVersions("/server-processes", "/server-processes", `\bfrom\s+server_processes\s+where\s+heartbeat_at\b`))

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/live/_test/disconnect":  noObject,
	"POST /api/v1/live/_test/rotate":      noObject,
	"POST /api/v1/writes/_test/slow":      noObject,
	"POST /api/v1/writes/_test/conflicts": noObject,
})

var _ = AddTestHookNames([]string{
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v1/writes/_test/conflicts",
	"DELETE /api/v1/writes/_test/conflicts/{id}",
	"GET /api/v1/writes/_test/attempts",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/source-maps/{file}": {
		{Name: "a name that is no chunk's map", Change: refusalPath("file", "index-tour.js"), Code: apicode.SourceMapNotFound},
	},
})

var _ = AddTourSteps("logs-platform", logsPlatformTourSteps)

// logsPlatformTourSteps are the route tour's steps of the event log: read whole, and a page above
// an id, newest first.
func logsPlatformTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/events", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "a page above an id, newest first", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"after": {"0"}, "sort": {"-id"}, "limit": {"5"}}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("misc-platform", miscPlatformTourSteps)

// miscPlatformTourSteps are the route tour's steps of the limits, the dashboard builds and a
// build's source map.
func miscPlatformTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/limit-set", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/dashboard-builds", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			// The map the tour's asset store holds (tourSourceMap); a name no build stored is the
			// object the path names, missing.
			Method: http.MethodGet, Pattern: "/source-maps/{file}", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"file": tourSourceMap}, As: alice}
			},
			Missing: []tourMissing{{Param: "file", Value: "index-unstored.js.map", Code: apicode.SourceMapNotFound}},
		},
	}
}

var _ = AddTourSteps("server-processes", serverProcessesTourSteps)

// serverProcessesTourSteps reads the live process registry without changing the tour's shared
// fleet. Its route-specific tests seed live and expired processes on databases of their own.
func serverProcessesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourPerson("alice")}
		},
	}}
}
