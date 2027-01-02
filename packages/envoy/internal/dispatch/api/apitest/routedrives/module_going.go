//go:build testhooks

package routedrives

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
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
	"GET /api/v2/going-conversations":      {Target: "/api/v2/going-conversations", Statement: apitest.StatementOf(`\bfrom\s+going_runs\s+c\b`)},
	"GET /api/v2/going-conversations/{id}": {Target: "/api/v2/going-conversations/$goingRun", Statement: apitest.StatementOf(`\bfrom\s+going_run_events\s+where\s+run_id\s*=\s*any\b`)},
	"GET /api/v2/me/approval-mode":         {Target: "/api/v2/me/approval-mode", Statement: apitest.StatementOf(`\bselect\s+coalesce\(\(select\s+going_mode\s+from\s+people\b`)},
})
