//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/follows": {Target: "/api/v2/follows?node=$followedAsk", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\b`)},
})
