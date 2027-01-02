//go:build testhooks

package routedrives

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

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
