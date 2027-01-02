//go:build testhooks

package testserver

import (
	"net/http"
	"strings"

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

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/issues/{key}/checks": {
		From: "GET /api/v1/issues/{key}/results", Target: "/api/v2/issues/$issue/checks",
		Change: func(drive *apitest.RowDrive) {
			for index, member := range drive.Volatile {
				drive.Volatile[index].Path = strings.Replace(member.Path, "checks.", "items.", 1)
			}
		},
	},
	"GET /api/v2/projects/{key}/spec-check-results": {
		From: "GET /api/v1/projects/{key}/results", Target: "/api/v2/projects/$project/spec-check-results?commit=0123456789abcdef0123456789abcdef01234567",
	},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/results", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/results?issue=" + w.Parent
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&limit=1"}}
	}},
})

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/ci-verification":     {Target: "/api/v2/ci-verification?issue=$issue&owner=$githubOwner&repo=$githubRepo&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Statement: apitest.StatementOf(`\brepo_chain\b`)},
	"GET /api/v2/ci-reconcile-passes": {Target: "/api/v2/ci-reconcile-passes", Statement: apitest.StatementOf(`\bci_reconcile_passes\b`)},
	"GET /api/v2/projects/{key}/spec-check-run-reads": {Target: "/api/v2/projects/$project/spec-check-run-reads?commit=0123456789abcdef0123456789abcdef01234567",
		Statement: apitest.StatementOf(`\bfrom\s+spec_check_run_reads\s+where\s+project_key\b`)},
	"GET /api/v2/projects/{key}/spec-sources": {Target: "/api/v2/projects/$project/spec-sources",
		Statement: apitest.StatementOf(`\bfrom\s+spec_sources\s+where\s+project_key\s*=\s*\$1\s+order\s+by\s+repo\b`)},
	"GET /api/v2/results":      {Target: "/api/v2/results?issue=$issue", Statement: apitest.StatementOf(`\bselect\s+count\(\*\)\s+from\s+check_results\b`)},
	"GET /api/v2/results/{id}": {Target: "/api/v2/results/$result", Statement: apitest.StatementOf(`\bwhere\s+check_results\.id\s*=\s*\$1`)},
})
