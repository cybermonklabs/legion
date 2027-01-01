//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/agents/states": {Target: "/api/v1/agents/states?id=$session", Statement: apitest.StatementOf(`\bleft\s+join\s+route_roster\s+r\s+on\s+true\b`)},
	"GET /api/v1/agents/{session_id}/stream/history": {
		Target:     "/api/v1/agents/$historySession/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		Target:     "/api/v2/agents/" + apitest.PlannerSessionID + "/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
	"GET /api/v2/agents/{session_id}/transcript": {
		Target:     "/api/v2/agents/" + apitest.PlannerSessionID + "/transcript?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/agents":                      {From: "GET /api/v1/agents"},
	"GET /api/v2/agents/states":               {From: "GET /api/v1/agents/states"},
	"GET /api/v2/agents/{session_id}/answers": {From: "GET /api/v1/agents/{session_id}/answers", Target: "/api/v2/agents/$session/answers?from=$answersSince"},
	"GET /api/v2/known-sessions":              {From: "GET /api/v1/agents/known", Target: "/api/v2/known-sessions?id=$session"},
})

var _ = getWriteDriveCopies.Add("getWriteDriveCopies", map[string]driveCopy{
	"GET /api/v2/agents/pods": {From: "GET /api/v1/agents/pods"},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/agents/{session_id}/answers", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/agents/" + apitest.AsOfListenerSession + "/answers?" + url.Values{"from": {w.since}}.Encode()
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&limit=1&offset=1"}}
	}},
})
