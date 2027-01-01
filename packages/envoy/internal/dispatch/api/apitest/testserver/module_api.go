//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/projects/{key}/work/admission-block": {Target: "/api/v2/projects/$project/work/admission-block?include=admission_block",
		Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	apitest.HeldTasksReadRow: {
		Target:       "/api/v2/projects/$outsideExecutor/work/held-tasks?include=held_tasks",
		Statement:    apitest.StatementOf(`\bfrom\s+workflow_task_attempts\s+a\s+join\s+workflow_task_slots\s+t\b.*\bwhere\s+a\.team_project\s*=\s*\$1\b`),
		ProvenDaemon: true,
	},
	"GET /api/v2/projects/{key}/work/order": {Target: "/api/v2/projects/$project/work/order",
		Statement: apitest.StatementOf(`\bselect\s+array\(select\s+key\s+from\s+issues\s+where\s+project_key\s*=\s*\$1\s+and\s+status\s*<>\s*all\(`)},
	"GET /api/v2/me/invocations/{id}": {Target: "/api/v2/me/invocations/drive-invocation",
		Statement: apitest.StatementOf(`\bfrom\s+request_invocations\b`)},
	"GET /api/v2/me/inbox": {Target: "/api/v2/me/inbox", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
		AlsoStatement: apitest.GateVersionProbe},
	"GET /api/v2/me/marks":             {Target: "/api/v2/me/marks?kind=issue", Statement: apitest.StatementOf(`\bfrom\s+user_issue_state\b`)},
	"GET /api/v2/me/marks/{kind}/{id}": {Target: "/api/v2/me/marks/document/$notes", Statement: apitest.StatementOf(`\bfrom\s+user_document_reads\b`)},
	"GET /api/v2/agents/{session_id}/check-ins": {Target: "/api/v2/agents/$session/check-ins",
		Statement: apitest.StatementOf(`\bfrom\s+public\.check_ins\s+ci\b`), Volatile: []apitest.VolatileMember{{Path: "now", Reason: apitest.ReadTime}}},
	"GET /api/internal/openapi": {
		Target: "/api/internal/openapi", FromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	},
	"GET /api/v2/openapi": {
		Target: "/api/v2/openapi", FromMemory: "the OpenAPI document is rendered from the mounted route table and held in memory",
	},
	"GET /api/v1/_test/read-check/{kind}/{id}": {Target: "/api/v1/_test/read-check/message/$message",
		Statement: apitest.StatementOf(`\bfrom\s+messages\s+m\s+where\s+m\.id\s*=\s*\$1\b`)},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/me/inbox", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v2/me/inbox" }), Window: apitest.MeInboxWindow},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2":                              {From: "GET /api/v1"},
	"GET /api/v2/me/threads":                   {From: "GET /api/v1/me/replies", Target: "/api/v2/me/threads?state=inbox"},
	"GET /api/v2/_test/read-check/{kind}/{id}": {From: "GET /api/v1/_test/read-check/{kind}/{id}", Target: "/api/v2/_test/read-check/message/$message"},
})
