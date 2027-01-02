//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = unreadableRowWritesByModule.Add("unreadableRowWritesByModule", map[string]func(s *UnreadableRowSeeds) []UnreadableRowWrite{
	"checks": func(s *UnreadableRowSeeds) []UnreadableRowWrite {
		return []UnreadableRowWrite{
			{Route: "PUT /api/v2/results/{id}/state retracted", Method: http.MethodPut, Path: "/api/v2/results/{id}/state",
				Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
				Missing: apicode.ResultNotFound, Seed: s.Result(false)},
			{Route: "PUT /api/v2/results/{id}/state retracted, recorded on the public child against its parent's check", Method: http.MethodPut, Path: "/api/v2/results/{id}/state",
				Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
				Missing: apicode.ResultNotFound, Seed: s.Result(true)},
			{Route: "PATCH /api/v2/results/{id} retracted", Method: http.MethodPatch, Path: "/api/v2/results/{id}",
				Body: map[string]any{"retracted": true, "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"retracted": true, "reason": 7}, namesSession: true,
				Missing: apicode.ResultNotFound, Seed: s.Result(false)},
			{Route: "PATCH /api/v2/results/{id} retracted, recorded on the public child against its parent's check", Method: http.MethodPatch, Path: "/api/v2/results/{id}",
				Body: map[string]any{"retracted": true, "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"retracted": true, "reason": 7}, namesSession: true,
				Missing: apicode.ResultNotFound, Seed: s.Result(true)},
		}
	},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/results", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/results?issue=" + w.Parent
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&limit=1"}}
	}},
	{Route: "GET /api/v2/results/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/results/" + w.result}}
	}},
})
