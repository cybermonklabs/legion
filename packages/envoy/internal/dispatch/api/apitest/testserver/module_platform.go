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
	"GET /api/v1/me/push": {Target: "/api/v1/me/push", Status: http.StatusForbidden,
		FromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/me/push": {Target: "/api/v2/me/push", Status: http.StatusForbidden,
		FromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/server-processes": {Target: "/api/v2/server-processes", Statement: apitest.StatementOf(`\bfrom\s+server_processes\s+where\s+heartbeat_at\b`)},
	"GET /api/v1/server-processes": {Target: "/api/v1/server-processes", Statement: apitest.StatementOf(`\bfrom\s+server_processes\s+where\s+heartbeat_at\b`)},
	"GET /api/v2/source-maps/{file}": {
		Target:     "/api/v2/source-maps/" + apitest.DriveSourceMap,
		FromMemory: "the drive's store of the dashboard builds' files is a fake that holds its one map in memory",
	},
})

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/dashboard-builds": {From: "GET /api/v1/dashboard/builds", Target: "/api/v2/dashboard-builds"},
	"GET /api/v2/events":           {From: "GET /api/v1/events/log", Target: "/api/v2/events?after=0"},
	"GET /api/v2/limit-set":        {From: "GET /api/v1/limits", Target: "/api/v2/limit-set"},
})
