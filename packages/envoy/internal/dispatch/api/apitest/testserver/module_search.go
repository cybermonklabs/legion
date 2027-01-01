//go:build testhooks

package testserver

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/search-records": {Target: "/api/v1/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
		Statement: apitest.StatementOf(`\bfrom\s+search_records\s+r\s+where\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/search-records":      {From: "GET /api/v1/search-records"},
	"GET /api/v2/search-coverage":     {From: "GET /api/v1/search/coverage", Target: "/api/v2/search-coverage"},
	"GET /api/v2/related-check-stats": {From: "GET /api/v1/related-checks", Target: "/api/v2/related-check-stats"},
	"GET /api/v2/search-results":      {From: "GET /api/v1/search/results", Target: "/api/v2/search-results?q=drive"},
})
