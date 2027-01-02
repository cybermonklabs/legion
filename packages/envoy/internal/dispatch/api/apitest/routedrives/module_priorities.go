//go:build testhooks

package routedrives

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/priorities":           {From: "GET /api/v1/priorities"},
	"GET /api/v2/priorities/{id}/acts": {From: "GET /api/v1/priorities/{id}/history", Target: "/api/v2/priorities/$priority/acts"},
})
