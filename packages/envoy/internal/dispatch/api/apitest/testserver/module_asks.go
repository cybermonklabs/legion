//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/asks", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/asks?sort=created_at&project=" + apitest.AsOfProject
		return []apitest.AsOfRead{{Target: list + "&include=thread"}, {Target: list + "&limit=1&offset=1"}}
	}, Window: asOfIsTheCut},
	{Route: "GET /api/v2/asks/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/asks/" + w.approval}, {Target: "/api/v2/asks/" + w.approval + "?include=thread"}}
	}},
	{Route: "GET /api/v2/issues/{key}/asks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/asks"
		return []apitest.AsOfRead{{Target: list + "?include=thread"}, {Target: list + "?state=open&limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/artifacts/{id}/asks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/artifacts/" + w.handbook + "/asks"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?state=open&include=thread"}, {Target: list + "?limit=1"}}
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
