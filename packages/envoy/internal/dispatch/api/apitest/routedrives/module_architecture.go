//go:build testhooks

package routedrives

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/projects/{key}/architecture":         {From: "GET /api/v1/projects/{key}/architecture"},
	"GET /api/v2/projects/{key}/architecture-sources": {From: "GET /api/v1/projects/{key}/architecture-sources"},
})
