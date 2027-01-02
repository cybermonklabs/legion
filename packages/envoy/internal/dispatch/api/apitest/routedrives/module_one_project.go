//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/projects/{key}": {Target: "/api/v2/projects/$project?include=sources,labels,daemon",
		Statement: apitest.StatementOf(`\bfrom\s+projects\s+p\b.*\bwhere\s+p\.key\s*=\s*\$1`)},
})
