//go:build testhooks

package routedrives

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/machine-logins": {Target: "/api/v2/machine-logins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/me/grants":      {Target: "/api/v2/me/grants", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/me/signins":     {Target: "/api/v2/me/signins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/users":          {Target: "/api/v2/users", Statement: apitest.StatementOf(`\bselect\s+email,\s*name\s+from\s+people\s+order\s+by\s+email\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/credential-requests": {
		From: "GET /api/v1/credential-requests", Target: "/api/v2/credential-requests",
		Change: func(drive *apitest.RowDrive) { drive.Status = http.StatusNotFound },
	},
	"GET /api/v2/me/credential-requests": {
		From: "GET /api/v1/credential-requests", Target: "/api/v2/me/credential-requests",
		Change: func(drive *apitest.RowDrive) { drive.Status = http.StatusNotFound },
	},
	"GET /api/v2/credential-grants":          {From: "GET /api/v1/credential-grants", Target: "/api/v2/credential-grants"},
	"GET /api/v2/me/agent-tokens":            {From: "GET /api/v1/me/agent-tokens"},
	"GET /api/v2/me":                         {From: "GET /api/v1/whoami", Target: "/api/v2/me"},
	"GET /api/v2/settings/credential-broker": {From: "GET /api/v1/credentials/capabilities", Target: "/api/v2/settings/credential-broker"},
})
