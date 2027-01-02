//go:build testhooks

package routedrives

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v1/settings/delivery": {Target: "/api/v1/settings/delivery", Statement: apitest.StatementOf(`\bfrom\s+delivery_settings\b`)},
	"GET /api/internal/merge-bot/first-readiness": {Target: "/api/internal/merge-bot/first-readiness?repo=" + apitest.DriveWindowRepo + "&numbers=1",
		Statement: apitest.StatementOf(`\bjoin\s+merge_bot_first_readiness\b`)},
	"GET /api/internal/merge-bot/state": {Target: "/api/internal/merge-bot/state?repo=" + apitest.DriveWindowRepo + "&at=" + time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_marks\b`)},
	"GET /api/internal/merge-bot/shadow": {Target: "/api/internal/merge-bot/shadow?repo=" + apitest.DriveWindowRepo + "&day=" + time.Now().UTC().Format(time.DateOnly),
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`), Status: http.StatusBadGateway},
	"GET /api/internal/merge-bot/groups": {Target: "/api/internal/merge-bot/groups?repo=" + apitest.DriveWindowRepo + "&day=" + time.Now().UTC().Format(time.DateOnly),
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`)},
	"GET /api/internal/merge-bot/journal": {Target: "/api/internal/merge-bot/journal?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_merges\b`)},
	"GET /api/internal/merge-bot/target-reports": {Target: "/api/internal/merge-bot/target-reports?repo=" + apitest.DriveWindowRepo + "&commit=0123456789abcdef0123456789abcdef01234567",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_target_report_chunks\b`)},
	"GET /api/internal/merge-bot/staging": {Target: "/api/internal/merge-bot/staging?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_stagings\b`)},
	"GET /api/v2/merge-bot/groups": {Target: "/api/v2/merge-bot/groups?repo=" + apitest.DriveWindowRepo + "&day=" + time.Now().UTC().Format(time.DateOnly),
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`)},
	"GET /api/v2/merge-bot/shadow": {Target: "/api/v2/merge-bot/shadow?repo=" + apitest.DriveWindowRepo + "&day=" + time.Now().UTC().Format(time.DateOnly),
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`), Status: http.StatusBadGateway},
	"GET /api/v2/merge-bot/staging": {Target: "/api/v2/merge-bot/staging?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_stagings\b`)},
	"GET /api/v2/merge-bot/journal": {Target: "/api/v2/merge-bot/journal?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_merges\b`)},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		Target:     "/api/v2/repositories/acme/widgets/forward-merge?base=main&from=1111111111111111111111111111111111111111&to=2222222222222222222222222222222222222222",
		FromMemory: "the drive rig has no conflict worker configured, so the read answers read=false without touching Postgres",
	},
	"GET /api/v2/covered-repositories": {
		Target:     "/api/v2/covered-repositories",
		FromMemory: "it refuses 403 SERVICE_CALLER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/merge-window/decisions": {
		Target:    "/api/internal/merge-window/decisions?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_window_events\b`),
	},
	"GET /api/internal/merge-window/labels": {
		Target:    "/api/internal/merge-window/labels?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_window_label_writes\b`),
	},
	"GET /api/v2/merge-window/decisions": {
		Target:    "/api/v2/merge-window/decisions?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_window_events\b`),
	},
	"GET /api/v2/merge-window/labels": {
		Target:    "/api/v2/merge-window/labels?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_window_label_writes\b`),
	},
	"GET /api/v2/merge-bot/target-reports": {Target: "/api/v2/merge-bot/target-reports?repo=" + apitest.DriveWindowRepo + "&commit=0123456789abcdef0123456789abcdef01234567",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_target_report_chunks\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/settings/delivery": {From: "GET /api/v1/settings/delivery"},
	"GET /api/v2/merge-window/tail": {From: "GET /api/v1/merge-window/repos/{owner}/{name}/tail", Target: "/api/v2/merge-window/tail?repo=$windowOwner/$windowRepo"},
})
