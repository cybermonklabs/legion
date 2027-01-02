//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/people": {Target: "/api/v2/people", Statement: apitest.StatementOf(`\bfrom\s+people\b`)},
})
