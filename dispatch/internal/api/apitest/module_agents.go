//go:build testhooks

package apitest

var _ = AddRows(GetWriteDrives, "GetWriteDrives", map[string]RowDrive{
	"GET /api/v1/agents/pods": {
		Target:    "/api/v1/agents/pods?id=" + DriveSession,
		Statement: StatementOf(`\binsert\s+into\s+podview_metric_cache\b`),
		Stored:    "select count(*) from podview_metric_cache where session_id = '" + DriveSession + "'",
	},
})
