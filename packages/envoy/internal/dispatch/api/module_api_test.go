package api

import (
	"net/http"
	"net/url"
	"testing"
)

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

var _ = AddTourSteps("index", indexTourSteps)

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

func miscAPITourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/openapi", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
	}
}
