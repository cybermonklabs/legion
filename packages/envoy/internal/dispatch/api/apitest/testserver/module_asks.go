//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/me/asks/waiting-count": {Target: "/api/v2/me/asks/waiting-count", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/me/asks/by-session":    {Target: "/api/v1/me/asks/by-session", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/projects/{key}/asks/waiting-count": {Target: "/api/v1/projects/$project/asks/waiting-count",
		Statement: apitest.InboxCountsStatement},
	"GET /api/v2/asks/{id}/rewrite":         {Target: "/api/v2/asks/$ask/rewrite", Statement: apitest.StatementOf(`\bjoin\s+ask_rewrites\b`), AlsoStatement: apitest.StatementOf(`\bnull::int,\s*null::text,`)},
	"GET /api/v2/asks/{id}/rewrites/stream": {Target: "/api/v2/asks/$ask/rewrites/stream", Statement: apitest.AskRewriteDraftRead},
	"GET /api/v2/asks": {
		Target:    "/api/v2/asks?project=$project&include=thread&limit=10",
		Statement: apitest.StatementOf(`\bfrom\s+asks\s+a\b`),
		Volatile:  []apitest.VolatileMember{{Path: "as_of", Reason: apitest.ReadTime}},
	},
	"GET /api/v2/asks/{id}":                {Target: "/api/v2/asks/$ask?include=thread", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)},
	"GET /api/v2/issues/{key}/ask-threads": {Target: "/api/v2/issues/$issue/ask-threads", Statement: apitest.StatementOf(`\bfrom\s+comments\s+c\s+where\s+c\.ask_id\s*=\s*a\.id\b`)},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/asks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		all, issue, document := "/api/v2/asks?project="+apitest.AsOfProject, "/api/v2/asks?issue="+w.Parent, "/api/v2/asks?artifact="+w.handbook
		return []apitest.AsOfRead{
			{Target: all + "&sort=created_at&include=thread"}, {Target: all + "&limit=1&offset=1"},
			{Target: issue + "&include=thread"}, {Target: issue + "&state=open&limit=1&offset=1"}, {Target: issue + "&sort=created_at&state=all&limit=200"},
			{Target: document}, {Target: document + "&state=open&include=thread"}, {Target: document + "&limit=1"},
		}
	}, Window: asOfIsTheCut},
	{Route: "GET /api/v2/asks/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/asks/" + w.approval}, {Target: "/api/v2/asks/" + w.approval + "?include=thread"}}
	}},
})

var _ = unreadableRowWritesByModule.Add("unreadableRowWritesByModule", map[string]func(s *UnreadableRowSeeds) []UnreadableRowWrite{
	"asks": func(s *UnreadableRowSeeds) []UnreadableRowWrite {
		return []UnreadableRowWrite{
			{Route: "PATCH /api/v2/asks/{id} question", Method: http.MethodPatch, Path: "/api/v2/asks/{id}",
				Body: map[string]any{"question": "Which way, reworded through /api/v2?"}, RefusedBody: map[string]any{"question": 7}, namesSession: true,
				Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 reword take?")},
			{Route: "PATCH /api/v2/asks/{id} asked_of", Method: http.MethodPatch, Path: "/api/v2/asks/{id}",
				Body: map[string]any{"asked_of": apitest.BrokerTestPerson}, RefusedBody: map[string]any{"asked_of": 7}, bodyPersonScope: true,
				Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 hand-on take?")},
			{Route: "PUT /api/v2/asks/{id}/state answered", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
				Body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
				RefusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil}, approveOnly: true, bodyPersonScope: true,
				Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 answer take?")},
			{Route: "PUT /api/v2/asks/{id}/state resolved", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
				Body: map[string]any{"state": "resolved", "reason": apitest.UnreadableRowReason}, RefusedBody: map[string]any{"state": "resolved", "reason": 7}, namesSession: true,
				Missing: apicode.AskNotFound, Seed: s.ApprovalRequest("The v2 resolve's approval request")},
			{Route: "PUT /api/v2/asks/{id}/state retracted", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
				Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowReason}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
				Missing: apicode.AskNotFound, Seed: s.ApprovalRequest("The v2 retraction's approval request")},
			{Route: "PUT /api/v2/asks/{id}/state declined", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
				Body: map[string]any{"state": "declined", "reason": apitest.UnreadableRowDecline}, RefusedBody: map[string]any{"state": "declined", "reason": 7}, bodyPersonScope: true,
				Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 decline take?")},
		}
	},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/me/answers":                        {From: "GET /api/v1/me/answers"},
	"GET /api/v2/me/asks/by-session":                {From: "GET /api/v1/me/asks/by-session"},
	"GET /api/v2/projects/{key}/asks/waiting-count": {From: "GET /api/v1/projects/{key}/asks/waiting-count"},
	"GET /api/v2/artifacts/{id}/asks":               {From: "GET /api/v1/artifacts/{id}/asks", Target: "/api/v2/artifacts/$guide/asks?include=thread&limit=10"},
	"GET /api/v2/issues/{key}/asks":                 {From: "GET /api/v1/issues/{key}/asks", Target: "/api/v2/issues/$issue/asks?include=thread&limit=10"},
})
