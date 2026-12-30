//go:build testhooks

package testserver

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/me/invocations/{id}": {Target: "/api/v2/me/invocations/drive-invocation",
		Statement: apitest.StatementOf(`\bfrom\s+request_invocations\b`)},
	"GET /api/v2/me/inbox": {Target: "/api/v2/me/inbox", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
		AlsoStatement: apitest.GateVersionProbe},
	"GET /api/v2/me/inbox/dismissed/{kind}/{id}": {Target: "/api/v2/me/inbox/dismissed/reply/$comment",
		Statement: apitest.StatementOf(`\bjoin\s+user_threads\s+t\s+on\s+t\.login\s*=\s*\$1\b`)},
	"GET /api/v2/me/marks":             {Target: "/api/v2/me/marks?kind=issue", Statement: apitest.StatementOf(`\bfrom\s+user_issue_state\b`)},
	"GET /api/v2/me/marks/{kind}/{id}": {Target: "/api/v2/me/marks/document/$notes", Statement: apitest.StatementOf(`\bfrom\s+user_document_reads\b`)},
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
	"GET /api/v2": {From: "GET /api/v1"},
	"GET /api/v2/me/inbox/dismissed": {From: "GET /api/v1/me/replies", Target: "/api/v2/me/inbox/dismissed", Change: func(drive *apitest.RowDrive) {
		drive.Statement = apitest.StatementOf(`\bselect\s+1\s+from\s+user_threads\s+kept\b`)
	}},
	"GET /api/v2/me/threads":                   {From: "GET /api/v1/me/replies", Target: "/api/v2/me/threads?state=inbox"},
	"GET /api/v2/_test/read-check/{kind}/{id}": {From: "GET /api/v1/_test/read-check/{kind}/{id}", Target: "/api/v2/_test/read-check/message/$message"},
})
