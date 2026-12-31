//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func init() {
	ReadRowDrives["GET /api/v2/workflow-changes"] = apitest.RowDrive{
		Target:    "/api/v2/workflow-changes?day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+workflow_tuples\b`),
	}
}
