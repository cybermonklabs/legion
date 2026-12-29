//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/credential-requests": {
		From: "GET /api/v1/credential-requests", Target: "/api/v2/credential-requests",
		Change: func(drive *apitest.RowDrive) { drive.Status = http.StatusNotFound },
	},
	"GET /api/v2/credential-grants":          {From: "GET /api/v1/credential-grants", Target: "/api/v2/credential-grants"},
	"GET /api/v2/machine-logins":             {From: "GET /api/v1/machine-logins"},
	"GET /api/v2/me/agent-tokens":            {From: "GET /api/v1/me/agent-tokens"},
	"GET /api/v2/users":                      {From: "GET /api/v1/users"},
	"GET /api/v2/me":                         {From: "GET /api/v1/whoami", Target: "/api/v2/me"},
	"GET /api/v2/me/signins":                 {From: "GET /api/v1/signins", Target: "/api/v2/me/signins"},
	"GET /api/v2/settings/credential-broker": {From: "GET /api/v1/credentials/capabilities", Target: "/api/v2/settings/credential-broker"},
})
