//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/search-records": {Target: "/api/v2/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
		Statement: apitest.StatementOf(`\bfrom\s+search_records\s+r\s+where\b`)},
	"GET /api/v2/search-coverage": {Target: "/api/v2/search-coverage", Statement: apitest.StatementOf(`\bwith\s+deltas\s+as\b`),
		Volatile: []apitest.VolatileMember{
			{Path: "kinds.*.oldest_lacking_seconds", Reason: "how long the oldest item lacking a vector has waited, counted to the moment of the read"},
			{Path: "total.oldest_lacking_seconds", Reason: "the same wait, over every kind"},
		}},
	"GET /api/v2/long-file-search-results": {Target: "/api/v2/long-file-search-results?q=drive", Statement: apitest.StatementOf(`\bfrom\s+file_text_pieces\s+p\s+where\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/related-check-stats": {From: "GET /api/v1/related-checks", Target: "/api/v2/related-check-stats"},
	"GET /api/v2/search-results":      {From: "GET /api/v1/search/results", Target: "/api/v2/search-results?q=drive"},
})
