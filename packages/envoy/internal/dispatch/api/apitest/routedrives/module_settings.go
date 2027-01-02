//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/settings": {Target: "/api/v2/settings", Statement: apitest.StatementOf(`\bfrom\s+new_issue_settings\b`)},
})
