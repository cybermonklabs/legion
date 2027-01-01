//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func init() {
	ReadRowDrives["GET /api/v2/merge-window/decisions"] = apitest.RowDrive{
		Target:    "/api/v2/merge-window/decisions?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_window_events\b`),
	}
}
