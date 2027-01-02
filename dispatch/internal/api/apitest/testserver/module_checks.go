//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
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
		}
	},
})
