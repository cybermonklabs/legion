//go:build testhooks

package testserver

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(unreadableRowWritesByModule, "unreadableRowWritesByModule", map[string]func(s *UnreadableRowSeeds) []UnreadableRowWrite{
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

var _ = apitest.AddRows(readDriveCopies, "readDriveCopies", map[string]driveCopy{
	"GET /api/v2/ci-reconcile-passes": {From: "GET /api/v1/ci-reconcile/passes", Target: "/api/v2/ci-reconcile-passes"},
	"GET /api/v2/issues/{key}/checks": {
		From: "GET /api/v1/issues/{key}/results", Target: "/api/v2/issues/$issue/checks",
		Change: func(drive *apitest.RowDrive) {
			for index, member := range drive.Volatile {
				drive.Volatile[index].Path = strings.Replace(member.Path, "checks.", "items.", 1)
			}
		},
	},
})

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/ci-verification": {Target: "/api/v2/ci-verification?issue=$issue&owner=$githubOwner&repo=$githubRepo&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Statement: apitest.StatementOf(`\brepo_chain\b`)},
	"GET /api/v1/ci-verification": {Target: "/api/v1/ci-verification?issue=$issue&owner=$githubOwner&repo=$githubRepo&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Statement: apitest.StatementOf(`\brepo_chain\b`)},
})
