//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func init() {
	ReadRowDrives["GET /api/v2/design-gate-changes"] = apitest.RowDrive{
		Target:    "/api/v2/design-gate-changes?day=" + apitest.SightDesignGateDay,
		Statement: apitest.StatementOf(`\bfrom\s+design_gate_changes\s+c\b`),
	}
}
