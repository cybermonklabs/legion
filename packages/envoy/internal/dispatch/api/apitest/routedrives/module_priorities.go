//go:build testhooks

package routedrives

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/priorities":           {Target: "/api/v2/priorities", Statement: apitest.StatementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+state\b`)},
	"GET /api/v2/priorities/{id}/acts": {Target: "/api/v2/priorities/$priority/acts", Statement: apitest.StatementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+id\b`)},
})
