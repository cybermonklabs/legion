//go:build testhooks

package routedrives

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/credential-grants":          {Target: "/api/v2/credential-grants", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/machine-logins":             {Target: "/api/v2/machine-logins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/me/agent-tokens":            {Target: "/api/v2/me/agent-tokens", Statement: apitest.StatementOf(`\bfrom\s+agent_read_tokens\s+where\s+owner\s*=\s*\$1\b`)},
	"GET /api/v2/me/signins":                 {Target: "/api/v2/me/signins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v2/settings/credential-broker": {Target: "/api/v2/settings/credential-broker", FromMemory: apitest.NoBroker},
	"GET /api/v2/users":                      {Target: "/api/v2/users", Statement: apitest.StatementOf(`\bselect\s+email,\s*name\s+from\s+people\s+order\s+by\s+email\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/credential-requests": {
		From: "GET /api/v1/credential-requests", Target: "/api/v2/credential-requests",
		Change: func(drive *apitest.RowDrive) { drive.Status = http.StatusNotFound },
	},
	"GET /api/v2/me": {From: "GET /api/v1/whoami", Target: "/api/v2/me"},
})
