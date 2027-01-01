//go:build testhooks

package apitest

var _ = AddRows(GetWriteDrives, "GetWriteDrives", map[string]RowDrive{
	"GET /api/v2/going-requests/{id}/stream": {
		Target: "/api/v2/going-requests/$going/stream",
		Stored: "select count(*) from going_request_parts where request_id = '$going'",
	},
})
