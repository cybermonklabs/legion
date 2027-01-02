//go:build testhooks

package routedrives

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/deploys": {From: "GET /api/v1/deploys"},
})
