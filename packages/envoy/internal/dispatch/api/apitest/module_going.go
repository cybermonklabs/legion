//go:build testhooks

package apitest

var _ = AddRows(GetWriteDrives, "GetWriteDrives", map[string]RowDrive{
	"GET /api/v2/going-requests/{id}/stream": {
		Target: "/api/v2/going-requests/$going/stream",
		Stored: "select count(*) from going_events where request_id = '$going'::uuid",
	},
	"GET /api/v2/assistant-runs/{id}": {
		Target: "/api/v2/assistant-runs/$assistantQuestion",
		Accept: "text/event-stream",
		Stored: "select count(*) from going_events where request_id = '$assistantQuestion'::uuid",
	},
})
