//go:build testhooks

package testserver

import (
	"net/url"
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var (
	continuedIssueList = apitest.StatementOf(`\binsert\s+into\s+issue_continuations\b.*\binsert\s+into\s+issue_continuation_keys\b`)
	continuedNextPage  = []apitest.VolatileMember{{Path: "next", Reason: "each read with continuation=true keeps a list of its own, which its next page names"}}
	plainIssueList     = apitest.StatementOf(`^\s*select\s+i\.key,\s*array\[.*\]\s+from\s*\(\s*select\b.*\bfrom\s+issues\s+i\s+where\b.*\blimit\s+\$4\s+offset\s+\$5\b`)
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/issues": {Target: "/api/v2/issues?project=$project&continuation=true&limit=1", Statement: continuedIssueList, Volatile: continuedNextPage,
		Plain: &apitest.RowDrive{Target: "/api/v2/issues?project=$project&limit=1", Statement: plainIssueList}},
	"GET /api/v2/projects/{key}/issues": {Target: "/api/v2/projects/$project/issues?continuation=true&limit=1", Statement: continuedIssueList, Volatile: continuedNextPage,
		Plain: &apitest.RowDrive{Target: "/api/v2/projects/$project/issues?limit=1", Statement: plainIssueList}},
	"GET /api/v2/projects/{key}/labels": {Target: "/api/v2/projects/$project/labels",
		Statement: apitest.StatementOf(`\bfrom\s+issues\s+i\s+cross\s+join\s+lateral\s+unnest\(i\.labels\)`)},
	"GET /api/v2/projects/{key}/rank-order": {Target: "/api/v2/projects/$project/rank-order",
		Statement: apitest.StatementOf(`\bselect\s+array\(select\s+key\s+from\s+issues\s+where\s+project_key\s*=\s*\$1\s+and\s+status\s*<>\s*all\(`)},
	"GET /api/v1/issues/{key}/map":   {Target: "/api/v1/issues/$issue/map", Statement: apitest.IssueMapReadStatement},
	"GET /api/v2/issues/{key}/close": {Target: "/api/v2/issues/$issue/close", Statement: apitest.StatementOf(`\bfrom\s+issue_close_requests\b`)},
	"GET /api/v2/issues/{key}/map":   {Target: "/api/v2/issues/$issue/map", Statement: apitest.IssueMapReadStatement},
	"GET /api/v2/issues/{key}/tree": {Target: "/api/v2/issues/$issue/tree",
		Statement: apitest.StatementOf(`\bfrom\s+comments\s+c\s+where\s+c\.issue_key\s*=\s*\$1\s+and\s+c\.deleted_at\s+is\s+null`)},
	"GET /api/v2/events/pages":                         {Target: "/api/v2/events/pages?issue=$issue", Statement: apitest.StatementOf(`\bfrom\s+events\s+e\b`)},
	"GET /api/v2/issues/{key}/pull-requests":           {Target: "/api/v2/issues/$pullRequestIssue/pull-requests", Statement: apitest.StatementOf(`\bfrom\s+pull_request_heads\s+h\b`)},
	"GET /api/v2/issues/{key}/role-holder-session-set": {Target: "/api/v2/issues/$issue/role-holder-session-set", Statement: apitest.StatementOf(`\bleft\s+join\s+issue_role_session_holders\b`)},
	"GET /api/v2/near-copy-checks/{id}":                {Target: "/api/v2/near-copy-checks/$nearCopy", Statement: apitest.StatementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v2/projects/{key}/near-copy-checks":      {Target: "/api/v2/projects/$project/near-copy-checks", Statement: apitest.StatementOf(`\bfrom\s+near_copy_checks\b`)},
})

var _ = apitest.AppendRows(&AsOfEqualityRows, "AsOfEqualityRows", asOfRoute, []AsOfRow{
	{Route: "GET /api/v2/issues/{key}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		include := "include=blocks,comment_count,open_asks,children,progress,approval_gate"
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues/" + w.Parent},
			{Target: "/api/v2/issues/" + w.Parent + "?" + include},
			{Target: "/api/v2/issues/" + w.child + "?exclude=artifacts"},
			{Target: "/api/v2/issues/" + w.other + "?exclude=artifacts&" + include},
		}
	}},
	{Route: "GET /api/v2/issues", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues?project=" + apitest.AsOfProject},
			{Target: "/api/v2/issues?advances=" + apitest.AsOfKeptPriority},
			{Target: "/api/v2/issues?" + url.Values{"ref": {apitest.AsOfExternalRef}}.Encode()},
			{Target: "/api/v2/issues?sort=rank&open=true&limit=1&offset=1"},
		}
	}},
	{Route: "GET /api/v2/issues/{key}/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		log := "/api/v2/issues/" + w.Parent + "/events"
		return []apitest.AsOfRead{{Target: log}, {Target: log + "?sort=-seq&limit=3&offset=2"}}
	}},
	{Route: "GET /api/v2/issues/{key}/runs", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v2/issues/" + w.Parent + "/runs" })},
	{Route: "GET /api/v2/projects/{key}/issues", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/issues"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?status=triage&priority=none"}, {Target: list + "?parent=" + w.Parent}}
	}},
})

var _ = readDriveCopies.Add("readDriveCopies", map[string]driveCopy{
	"GET /api/v2/issues/{key}/collaborators": {From: "GET /api/v1/issues/{key}/collaborators"},
	"GET /api/v2/issues/{key}/subscribers":   {From: "GET /api/v1/issues/{key}/subscribers"},
	"GET /api/v2/settings/new-issue":         {From: "GET /api/v1/settings/new-issue"},
	"GET /api/v2/issues/{key}": {
		From: "GET /api/v1/issues/{key}", Target: "/api/v2/issues/$issue?include=design_gates,reach,legion,timeline,milestones",
		Change: issueReadWithTimelineAndMilestones,
	},
	"GET /api/v2/issues/{key}/events":            {From: "GET /api/v1/issues/{key}/events"},
	"GET /api/v2/issues/{key}/role-holder-set":   {From: "GET /api/v1/issues/{key}/role-holders", Target: "/api/v2/issues/$issue/role-holder-set"},
	"GET /api/v2/issues/{key}/reference-summary": {From: "GET /api/v1/issues/{key}/references", Target: "/api/v2/issues/$issue/reference-summary"},
})

func issueReadWithTimelineAndMilestones(drive *apitest.RowDrive) {
	drive.AlsoStatements = []*regexp.Regexp{
		apitest.StatementOf(`\bfrom\s+workflow_tuples\s+part,\s*lateral\b`),
		apitest.StatementOf(`\btransaction_timestamp\(\) from issues where\b`),
		apitest.StatementOf(`\bfrom\s+workflow_tuples\s+member\b`),
	}
	drive.Volatile = []apitest.VolatileMember{{Path: "timeline.as_of", Reason: "the timeline dates each read at its database snapshot"}}
}
