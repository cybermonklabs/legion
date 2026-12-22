package api

import (
	"net/http"
	"net/url"
	"testing"
)

// The routes module dispatch-api holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-api",
	"GET /api/v2",
	"GET /api/v2/openapi",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v2/openapi": {
		target: "/api/v2/openapi", fromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2": {from: "GET /api/v1"},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v2", class: noVersion, handler: "(*server).getRouteIndexV2"},
	// getOpenAPIV2 writes the OpenAPI document servedOpenAPI.load renders once from the mounted route declarations (renderV2OpenAPIDocument) and reads no table.
	{route: "GET /api/v2/openapi", class: noVersion, handler: "(*server).getOpenAPIV2"},
})

var _ = AddTourSteps("index", indexTourSteps)

// indexTourSteps are the route tour's steps of the route index, GET /api/v2: read whole, as a
// request naming no limit reads it, and a page of it.
func indexTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "", Name: "a page of it", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"limit": {"2"}, "offset": {"1"}}}
			},
		},
	}
}

var _ = AddTourSteps("misc-api", miscAPITourSteps)

// miscAPITourSteps is the route tour's step of the OpenAPI document.
func miscAPITourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/openapi", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
	}
}
