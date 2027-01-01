//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/request-keys/{key}/received": {Target: "/api/v1/request-keys/drive-upload/received",
		FromMemory: "it answers this process's count of a body its keyed layer reads now", Status: http.StatusNotFound},
	"GET /api/v2/request-keys/{key}/received": {Target: "/api/v2/request-keys/drive-upload/received",
		FromMemory: "it answers this process's count of a body its keyed layer reads now", Status: http.StatusNotFound},
	"GET /api/v2/me/push": {Target: "/api/v2/me/push", Status: http.StatusForbidden,
		FromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/server-processes":      {Target: "/api/v2/server-processes", Statement: apitest.StatementOf(`\bfrom\s+server_processes\s+where\s+heartbeat_at\b`)},
	"GET /api/v1/writes/_test/attempts": {Target: "/api/v1/writes/_test/attempts?method=POST&path=/api/v1/issues", FromMemory: apitest.TestHookRead},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/dashboard-builds":          {From: "GET /api/v1/dashboard/builds", Target: "/api/v2/dashboard-builds"},
	"GET /api/v2/events":                    {From: "GET /api/v1/events/log", Target: "/api/v2/events?after=0"},
	"GET /api/v2/issues/{key}/event-list":   {From: "GET /api/v1/issues/{key}/events", Target: "/api/v2/issues/$issue/event-list"},
	"GET /api/v2/artifacts/{id}/event-list": {From: "GET /api/v1/artifacts/{id}/events", Target: "/api/v2/artifacts/$guide/event-list"},
	"GET /api/v2/limit-set":                 {From: "GET /api/v1/limits", Target: "/api/v2/limit-set"},
	"GET /api/v2/_test/writes/attempts":     {From: "GET /api/v1/writes/_test/attempts", Target: "/api/v2/_test/writes/attempts?method=POST&path=/api/v1/issues"},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/events", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v2/events?after=0" })},
	{Route: "GET /api/v2/issues/{key}/event-list", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v2/issues/" + w.Parent + "/event-list" })},
	{Route: "GET /api/v2/artifacts/{id}/event-list", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v2/artifacts/" + w.handbook + "/event-list" })},
})
