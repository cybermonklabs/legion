//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/agents/states": {Target: "/api/v1/agents/states?id=$session", Statement: apitest.StatementOf(`\bleft\s+join\s+route_roster\s+r\s+on\s+true\b`)},
	"GET /api/v1/agents/{session_id}/stream/history": {
		Target:     "/api/v1/agents/$historySession/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
	"GET /api/v2/agents": {Target: "/api/v2/agents", Statement: apitest.StatementOf(`\bfrom\s+agent_roster\s+r\b`)},
	"GET /api/v2/agents/{session_id}/stream/history": {
		Target:     "/api/v2/agents/" + apitest.PlannerSessionID + "/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/agents/states":               {From: "GET /api/v1/agents/states"},
	"GET /api/v2/agents/{session_id}/answers": {From: "GET /api/v1/agents/{session_id}/answers", Target: "/api/v2/agents/$session/answers?from=$answersSince"},
	"GET /api/v2/known-sessions":              {From: "GET /api/v1/agents/known", Target: "/api/v2/known-sessions?id=$session"},
})

var _ = getWriteDriveCopies.Add("getWriteDriveCopies", map[string]driveCopy{
	"GET /api/v2/agents/pods": {From: "GET /api/v1/agents/pods"},
})
