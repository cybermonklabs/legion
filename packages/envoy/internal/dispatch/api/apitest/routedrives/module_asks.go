//go:build testhooks

package routedrives

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/me/asks/waiting-count": {Target: "/api/v2/me/asks/waiting-count", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/me/asks/by-session":    {Target: "/api/v1/me/asks/by-session", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/projects/{key}/asks/waiting-count": {Target: "/api/v1/projects/$project/asks/waiting-count",
		Statement: apitest.InboxCountsStatement},
	"GET /api/v2/asks/{id}/rewrite":         {Target: "/api/v2/asks/$ask/rewrite", Statement: apitest.StatementOf(`\bjoin\s+ask_rewrites\b`), AlsoStatements: []*regexp.Regexp{apitest.StatementOf(`\bnull::int,\s*null::text,`)}},
	"GET /api/v2/asks/{id}/rewrites/stream": {Target: "/api/v2/asks/$ask/rewrites/stream", Statement: apitest.AskRewriteDraftRead},
	"GET /api/v2/asks": {
		Target:    "/api/v2/asks?project=$project&include=thread&limit=10",
		Statement: apitest.StatementOf(`\bfrom\s+asks\s+a\b`),
		Volatile:  []apitest.VolatileMember{{Path: "as_of", Reason: apitest.ReadTime}},
	},
	"GET /api/v2/asks/{id}":                {Target: "/api/v2/asks/$ask?include=thread", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)},
	"GET /api/v2/issues/{key}/ask-threads": {Target: "/api/v2/issues/$issue/ask-threads", Statement: apitest.StatementOf(`\bfrom\s+comments\s+c\s+where\s+c\.ask_id\s*=\s*a\.id\b`)},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/me/answers":                        {From: "GET /api/v1/me/answers"},
	"GET /api/v2/me/asks/by-session":                {From: "GET /api/v1/me/asks/by-session"},
	"GET /api/v2/projects/{key}/asks/waiting-count": {From: "GET /api/v1/projects/{key}/asks/waiting-count"},
	"GET /api/v2/artifacts/{id}/asks":               {From: "GET /api/v1/artifacts/{id}/asks", Target: "/api/v2/artifacts/$guide/asks?include=thread&limit=10"},
	"GET /api/v2/issues/{key}/asks":                 {From: "GET /api/v1/issues/{key}/asks", Target: "/api/v2/issues/$issue/asks?include=thread&limit=10"},
})
