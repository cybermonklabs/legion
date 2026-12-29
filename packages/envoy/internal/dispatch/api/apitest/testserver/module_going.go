//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/going-actions":       {From: "GET /api/v1/going/catalogue", Target: "/api/v2/going-actions"},
	"GET /api/v2/settings/text-model": {From: "GET /api/v1/going/capability", Target: "/api/v2/settings/text-model"},
})

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/going-runs/{id}":        {Target: "/api/v2/going-runs/$goingRun", Statement: apitest.StatementOf(`\bfrom\s+going_runs\s+r\s+where\b`)},
	"GET /api/v2/going-runs/{id}/events": {Target: "/api/v2/going-runs/$goingRun/events", Statement: apitest.StatementOf(`\bfrom\s+going_run_events\b`)},
	"GET /api/v2/going-runs/{id}/plan": {
		Target:    "/api/v2/going-runs/$goingRun/plan",
		Statement: apitest.StatementOf(`\bfrom\s+going_plans\s+p\b`),
		Status:    http.StatusNotFound,
	},
})
