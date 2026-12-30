//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var searchEngineReadingStatement = apitest.StatementOf(`\bfrom\s+\(select\s+websearch_to_tsquery\('english',\s*r\.text\)\s+as\s+full,\s*r\.text\s+` +
	`from\s+\(select\s+` + regexp.QuoteMeta(core.SearchWebsearchTextForTest) + `\s+as\s+text\)\s+r\)`)

var ReadRowDrives = map[string]apitest.RowDrive{
	"GET /api/v1":               {Target: "/api/v1", FromMemory: "the route index is built in memory when the table is registered"},
	"GET /api/v1/schema/blocks": {Target: "/api/v1/schema/blocks", FromMemory: "the block schema is a constant of the document package"},
	"GET /api/v1/limits":        {Target: "/api/v1/limits", FromMemory: "the limits are constants"},
	"GET /api/v1/deploys":       {Target: "/api/v1/deploys?repo=$githubOwner/$githubRepo", Statement: apitest.StatementOf(`\bfrom\s+deploys\b`)},
	"GET /api/v1/projects":      {Target: "/api/v1/projects", Statement: apitest.StatementOf(`\bcoalesce\(open_asks\.total\b`)},
	"GET /api/v2/legion/admission-blocks": {Target: "/api/v2/legion/admission-blocks",
		Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	"GET /api/v1/request-keys/{key}/received": {Target: "/api/v1/request-keys/drive-upload/received",
		FromMemory: "it answers this process's count of a body its keyed layer reads now", Status: http.StatusNotFound},
	"GET /api/v2/request-keys/{key}/received": {Target: "/api/v2/request-keys/drive-upload/received",
		FromMemory: "it answers this process's count of a body its keyed layer reads now", Status: http.StatusNotFound},
	"GET /api/v2/me/invocations/{id}": {Target: "/api/v2/me/invocations/drive-invocation",
		Statement: apitest.StatementOf(`\bfrom\s+request_invocations\b`)},
	"GET /api/v1/projects/{key}/artifacts": {Target: "/api/v1/projects/$project/artifacts",
		Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+project_key\s*=\s*\$1\s+and\s+not\s+is_primary\b`)},
	"GET /api/v1/projects/{key}/controller": {
		Target:    "/api/v1/projects/$project/controller",
		Statement: apitest.ProjectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/controller": {
		Target:    "/api/v2/projects/$project/controller",
		Statement: apitest.ProjectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/labels": {Target: "/api/v2/projects/$project/labels",
		Statement: apitest.StatementOf(`\bfrom\s+issues\s+i\s+cross\s+join\s+lateral\s+unnest\(i\.labels\)`)},
	"GET /api/v2/projects/{key}/rank-order": {Target: "/api/v2/projects/$project/rank-order",
		Statement: apitest.StatementOf(`\bselect\s+array\(select\s+key\s+from\s+issues\s+where\s+project_key\s*=\s*\$1\s+and\s+status\s*<>\s*all\(`)},
	apitest.OutsideTaskGrantsReadRow: {
		Target:       "/api/v2/projects/$outsideExecutor/outside-task-grants",
		Statement:    apitest.StatementOf(`\bfrom\s+workflow_task_attempts\s+a\s+join\s+workflow_task_slots\s+t\b.*\bwhere\s+a\.team_project\s*=\s*\$1\b`),
		ProvenDaemon: true,
	},
	"GET /api/v1/projects/{key}/related": {
		Target:    "/api/v1/projects/$relatedProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask",
		Statement: apitest.StatementOf(`\btext_lexemes\s+as\s*\(`),
	},
	"GET /api/v1/github/app-installation/{owner}/{repo}": {Target: "/api/v1/github/app-installation/$githubOwner/$githubRepo",
		Statement: apitest.StatementOf(`\bfrom\s+github_rate_limits\s+where\s+scope\b`)},
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {
		Target:      "/api/v1/repositories/$githubOwner/$githubRepo/snippet?blob=" + apitest.ShaOne + "/" + apitest.DriveSnippetPath + "&from=1&to=2",
		Statement:   apitest.StatementOf(`\bfrom\s+projects\s+p\s+where\s+p\.key\s*=\s*any\(\$1::text\[\]\)\s+and\s+p\.default_repo\s*=\s*\$2::text\b`),
		ExpiredLink: true,
	},
	"GET /api/v1/settings/architecture-sources":       {Target: "/api/v1/settings/architecture-sources", Statement: apitest.StatementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-sources": {Target: "/api/v1/projects/$project/architecture-sources", Statement: apitest.StatementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-source":  {Target: "/api/v1/projects/$project/architecture-source", Statement: apitest.StatementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture": {Target: "/api/v1/projects/$project/architecture",
		Statement: apitest.StatementOf(`\bfrom\s+components\s+c\s+join\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/spec-sources": {Target: "/api/v1/projects/$project/spec-sources",
		Statement: apitest.StatementOf(`\bfrom\s+spec_sources\s+where\s+project_key\s*=\s*\$1\s+order\s+by\s+repo\b`)},
	"GET /api/v1/projects/{key}/results": {Target: "/api/v1/projects/$project/results?commit=0123456789abcdef0123456789abcdef01234567",
		Statement: apitest.StatementOf(`\bfrom\s+spec_check_results\s+where\s+project_key\b`)},
	"GET /api/v1/projects/{key}/plans": {Target: "/api/v1/projects/$project/plans",
		Statement: apitest.StatementOf(`\bwith\s+finished\s+as\b`)},
	"GET /api/v1/settings/project-default-assignees": {Target: "/api/v1/settings/project-default-assignees",
		Statement: apitest.StatementOf(`\bselect\s+key,\s*default_assignee\s+from\s+projects\b`)},
	"GET /api/v1/settings/new-issue":           {Target: "/api/v1/settings/new-issue", Statement: apitest.StatementOf(`\bfrom\s+new_issue_settings\b`)},
	"GET /api/v1/settings/delivery":            {Target: "/api/v1/settings/delivery", Statement: apitest.StatementOf(`\bfrom\s+delivery_settings\b`)},
	"GET /api/v1/projects/{key}/legion/daemon": {Target: "/api/v1/projects/$project/legion/daemon", Statement: apitest.StatementOf(`\bfrom\s+legion_settings\s+where\s+project\b`)},
	"GET /api/v1/projects/{key}/legion/fence": {Target: "/api/v1/projects/$project/legion/fence",
		Statement: apitest.StatementOf(`\bselect\s+epoch,\s*raised_at,\s*raised_by\s+from\s+legion_fences\s+where\s+project_key\s*=\s*\$1\b`)},
	"GET /api/v1/projects/{key}/legion/board": {Target: "/api/v1/projects/$project/legion/board", Statement: apitest.StatementOf(`\bfrom\s+legion_reads\b`),
		Volatile: []apitest.VolatileMember{
			{Path: "computed_at", Reason: apitest.ReadTime},
			{Path: "telemetry.window.from", Reason: "seven days before the moment of the read, which each read takes from its own clock"},
			{Path: "telemetry.window.to", Reason: apitest.ReadTime},
		}},
	"GET /api/v1/projects/{key}/legion/observations": {
		Target:    "/api/v1/projects/$project/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		Statement: apitest.StatementOf(`\bfrom\s+legion_observations\s+where\s+project\b`),
	},
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail": {Target: "/api/v1/merge-window/repos/$windowOwner/$windowRepo/tail",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_queue_reads\s+where\s+repo\s*=\s*\$1\b`),
		Volatile:  []apitest.VolatileMember{{Path: "made_at", Reason: apitest.ReadTime}}},
	"GET /api/v2/merge-bot/groups": {Target: "/api/v2/merge-bot/groups?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`)},
	"GET /api/v2/merge-bot/shadow": {Target: "/api/v2/merge-bot/shadow?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_groups\b`), Status: http.StatusBadGateway},
	"GET /api/v2/merge-bot/staging": {Target: "/api/v2/merge-bot/staging?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_stagings\b`)},
	"GET /api/v2/merge-bot/tree-checks": {Target: "/api/v2/merge-bot/tree-checks?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_tree_checks\b`)},
	"GET /api/v2/merge-bot/journal": {Target: "/api/v2/merge-bot/journal?repo=" + apitest.DriveWindowRepo + "&day=2026-12-07",
		Statement: apitest.StatementOf(`\bfrom\s+merge_bot_merges\b`)},
	"GET /api/v1/ci-reconcile/passes": {Target: "/api/v1/ci-reconcile/passes", Statement: apitest.StatementOf(`\bci_reconcile_passes\b`)},
	"GET /api/v1/me/agent-tokens":     {Target: "/api/v1/me/agent-tokens", Statement: apitest.StatementOf(`\bfrom\s+agent_read_tokens\s+where\s+owner\s*=\s*\$1\b`)},
	"GET /api/v1/users":               {Target: "/api/v1/users", Statement: apitest.StatementOf(`\bselect\s+email\s+from\s+people\s+order\s+by\s+email\b`)},
	"GET /api/v1/people":              {Target: "/api/v1/people", Statement: apitest.StatementOf(`\bselect\s+name,\s*email\s+from\s+people\s+order\s+by\s+email\b`)},
	"GET /api/v1/people/{login}/nodes": {Target: "/api/v1/people/$person/nodes",
		Statement: apitest.StatementOf(`\bjoin\s+comments\s+c\s+on\s+h\.from_kind\b`)},
	"GET /api/v1/whoami": {Target: "/api/v1/whoami", FromMemory: "it answers the credential the request resolved", Credential: &apitest.CredentialAnswer{
		Reason:  "whoami answers the credential's own scopes: a read-only one's hold read and never approve, its writer's do not hold read",
		Members: []string{"scopes"},
		Holds:   apitest.HoldsReadAndNotApprove,
	}},
	"GET /api/v1/dashboard/builds":        {Target: "/api/v1/dashboard/builds", Statement: apitest.StatementOf(`\bfrom\s+dashboard_builds\b`)},
	"GET /api/v1/priorities":              {Target: "/api/v1/priorities", Statement: apitest.StatementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+state\b`)},
	"GET /api/v1/priorities/{id}/history": {Target: "/api/v1/priorities/$priority/history", Statement: apitest.StatementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+id\b`)},
	"GET /api/v1/issues":                  {Target: "/api/v1/issues?project=$project", Statement: apitest.StatementOf(`\bwith\s+recursive\s+advances_originating\s+as\b`)},
	"GET /api/v1/issues/resolve":          {Target: "/api/v1/issues/resolve?ref=$issue", Statement: apitest.StatementOf(`\bselect\s+key\s+from\s+issues\s+where\s+key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}":            {Target: "/api/v1/issues/$issue", Statement: apitest.StatementOf(`\bfrom\s+design_gates\s+where\s+issue\b`)},
	"GET /api/v1/issues/{key}/map":        {Target: "/api/v1/issues/$issue/map", Statement: apitest.IssueMapReadStatement},
	"GET /api/v2/issues/{key}/close":      {Target: "/api/v2/issues/$issue/close", Statement: apitest.StatementOf(`\bfrom\s+issue_close_requests\b`), ReadsForWriter: true},
	"GET /api/v2/issues/{key}/map":        {Target: "/api/v2/issues/$issue/map", Statement: apitest.IssueMapReadStatement},
	"GET /api/v2/issues/{key}/tree": {Target: "/api/v2/issues/$issue/tree",
		Statement: apitest.StatementOf(`\bfrom\s+comments\s+c\s+where\s+c\.issue_key\s*=\s*\$1\s+and\s+c\.deleted_at\s+is\s+null`)},
	"GET /api/v2/issues/{key}/workflow": {
		Target:        "/api/v2/issues/$workflowIssue/workflow",
		Statement:     apitest.TaskSlotReadStatement,
		AlsoStatement: apitest.StatementOf(`\bfrom\s+workflow_task_pull_requests\s+b\s+where\s+b\.issue_key\s*=\s*\$1\b.*\bleft\s+join\s+merge_window_repositories\s+r\b`),
	},
	apitest.TaskLaunchReadRow: {
		Target:        "/api/v2/issues/$liveLaunchIssue/runs/$liveLaunchRun/launches/1?task=" + apitest.ReadProbeTask,
		Statement:     apitest.TaskSlotReadStatement,
		AlsoStatement: apitest.StatementOf(`\bfrom\s+workflow_run_launches\s+where\s+issue_key\s*=\s*\$1\b`),
		ProvenSession: true,
	},
	apitest.RunReportReadRow: {
		Target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/report",
		StepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/report",
		Statement:        apitest.StatementOf(apitest.ReportReadIssueScope + `\s+order\s+by\s+\(r\.state\s*=\s*'historical'\),\s*r\.seq\s+desc\s+limit\s+1\b`),
		ProvenSession:    true,
	},
	apitest.ReceiptReadRow: {
		Target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/reports/$workflowReceipt",
		StepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/reports/$reportReceipt",
		Statement:        apitest.StatementOf(apitest.ReportReadIssueScope + `\s+and\s+r\.id\s*=\s*\$3\b`),
		ProvenSession:    true,
	},
	"GET /api/v1/issues/{key}/summary":    {Target: "/api/v1/issues/$issue/summary", Statement: apitest.StatementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`)},
	"GET /api/v1/issues/{key}/events":     {Target: "/api/v1/issues/$issue/events", Statement: apitest.StatementOf(`\bselect\s+i\.last_seq,\s*i\.created_at,.*\bfrom\s+issues\s+i\s+where\s+i\.key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/references": {Target: "/api/v1/issues/$issue/references", Statement: apitest.StatementOf(regexp.QuoteMeta(refs.ClosureTag))},
	"GET /api/v1/issues/{key}/collaborators": {Target: "/api/v1/issues/$issue/collaborators",
		Statement: apitest.StatementOf(`\bselect\s+assignee\s+from\s+issues\s+where\s+key\b`)},
	"GET /api/v1/reference-reads": {
		Target: "/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fissues%2F$issue%2Fsummary" +
			"&read=%2Fapi%2Fv1%2Fasks%2F$ask" +
			"&read=%2Fapi%2Fv1%2Fcomments%2F$comment" +
			"&read=%2Fapi%2Fv1%2Freferences%2Fquestions%3Fkind%3Dartifact%26id%3D$spec",
		Statement:     apitest.StatementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`),
		AlsoStatement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
	},
	"GET /api/v1/references":           {Target: "/api/v1/references?to=$issueRef&since=0", Statement: apitest.StatementOf(`\bfrom\s+graph_edges\s+g\b`)},
	"GET /api/v1/references/questions": {Target: "/api/v1/references/questions?kind=artifact&id=$spec", Statement: apitest.StatementOf(`\bfrom\s+\(values\s+\(\$1::uuid\)\)\s+d\s+\(id\)`)},
	"GET /api/v1/reference-targets":    {Target: "/api/v1/reference-targets?ref=$issueRef&ref=$specRef", Statement: apitest.StatementOf(`\ba\.ref_key,\s*a\.issue_key\b`)},
	"GET /api/v1/block-links":          {Target: "/api/v1/block-links?from=$linksRef&to=$specRef", Statement: apitest.StatementOf(`\bblock_refs\b`)},
	"GET /api/v1/lenses":               {Target: "/api/v1/lenses?on=$issueRef", Statement: apitest.StatementOf(`\bt\.to_kind\s*=\s*\$1\s+and\s+t\.to_id\s*=\s*\$2\s+and\s+t\.kind\s*=\s*'part_of'\s+and\s+t\.from_kind\s*=\s*'lens'`)},
	"GET /api/v1/issues/{key}/subscribers": {Target: "/api/v1/issues/$issue/subscribers",
		Statement: apitest.StatementOf(`\bselect\s+i\.project_key,\s*p\.visibility\s*=\s*'private'\s+from\s+(public\.)?issues\s+i\s+join\s+(public\.)?projects\b`)},
	"GET /api/v1/issues/{key}/artifacts": {Target: "/api/v1/issues/$issue/artifacts", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+issue_key\s*=\s*\$1\s+and\s+artifact_deletions\.deleted_at\s+is\s+null\s+and\s+not\s+exists\s*\(\s*select\s+1\s+from\s+artifact_retirements\b`)},
	"GET /api/v1/issues/{key}/results": {Target: "/api/v1/issues/$issue/results", Statement: apitest.StatementOf(`\bfrom\s+branch_commits\s+where\s+repo\b`),
		Volatile: []apitest.VolatileMember{
			{Path: "checks.*.compared_with.*.learned_at.at", Reason: "the moment the read learned a pull request's head from GitHub, its own clock: the read-only read stores nothing and keeps nothing after its request, so its writer's read asks GitHub again"},
			{Path: "checks.*.results.*.commit_stands.basis.learned_at.at", Reason: "the same moment, on the basis each result stands at"},
			{Path: "checks.*.pass_stands.subjects.*.basis.learned_at.at", Reason: "the same moment, on the basis each subject's pass stands at"},
		}},
	"GET /api/v1/issues/{key}/coverage":      {Target: "/api/v1/issues/$issue/coverage", Statement: apitest.StatementOf(`\bt\.type\s*=\s*'requirement'`)},
	"GET /api/v1/issues/{key}/messages":      {Target: "/api/v1/issues/$issue/messages", Statement: apitest.StatementOf(`\bfrom\s+messages\s+where\s+issue_key\s*=\s*\$1\s+and\s+in_reply_to\s+is\s+null\b`)},
	"GET /api/v1/issues/{key}/messages/{id}": {Target: "/api/v1/issues/$issue/messages/$message", Statement: apitest.StatementOf(`\bfrom\s+messages\s+where\s+id\s*=\s*\$1\s+and\s+issue_key\s*=\s*\$2\b`)},
	"GET /api/v1/issues/{key}/handoffs":      {Target: "/api/v1/issues/$issue/handoffs", Statement: apitest.StatementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+order\s+by\b`)},
	"GET /api/v1/issues/{key}/handoffs/bodies": {Target: "/api/v1/issues/$issue/handoffs/bodies?ids=$handoff",
		Statement: apitest.StatementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\s+id\s*=\s*any\b`)},
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest": {Target: "/api/v1/issues/$issue/handoffs/$phase/latest",
		Statement: apitest.StatementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\s+phase\b`)},
	"GET /api/v1/issues/{key}/steps":        {Target: "/api/v1/issues/$issue/steps", Statement: apitest.StatementOf(`\bfrom\s+workflow_tuples\s+t\s+join\s+workflow_nodes\s+n\b`)},
	"GET /api/v1/issues/{key}/constraints":  {Target: "/api/v1/issues/$issue/constraints", Statement: apitest.StatementOf(`\bt\.to_kind\s*=\s*'issue'\s+and\s+t\.to_id\s*=\s*\$1\s+and\s+t\.kind\s*=\s*'part_of'\s+and\s+t\.from_kind\s*=\s*'constraint'`)},
	"GET /api/v1/issues/{key}/proposed":     {Target: "/api/v1/issues/$issue/proposed", Statement: apitest.StatementOf(`\bfrom\s+graph_nodes\s+held\s+where\s+held\.state\s*=\s*'proposed'`)},
	"GET /api/v1/issues/{key}/role-holders": {Target: "/api/v1/issues/$issue/role-holders", Statement: apitest.StatementOf(`\bleft\s+join\s+issue_role_session_holders\b`)},
	"GET /api/v1/issues/{key}/legion":       {Target: "/api/v1/issues/$issue/legion", Statement: apitest.StatementOf(`\bfrom\s+workflow_tuples\s+part,\s*lateral\b`)},
	"GET /api/v1/handoffs/{id}":             {Target: "/api/v1/handoffs/$handoff", Statement: apitest.StatementOf(`\bfrom\s+handoffs\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/messages/{id}":             {Target: "/api/v1/messages/$message", Statement: apitest.StatementOf(`\bwith\s+recursive\s+thread\s+as\b`)},
	"GET /api/v1/messages/{id}/blocks":      {Target: "/api/v1/messages/$message/blocks", Statement: apitest.StatementOf(`\bfrom\s+messages\s+m\s+left\s+join\s+message_bl`)},
	"GET /api/v1/messages/{id}/history":     {Target: "/api/v1/messages/$correctedMessage/history", Statement: apitest.StatementOf(apitest.PostHistoryStatement)},
	"GET /api/v1/inbox": {Target: "/api/v1/inbox", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
		AlsoStatement: apitest.GateVersionProbe},
	"GET /api/v2/me/inbox": {Target: "/api/v2/me/inbox", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`),
		AlsoStatement: apitest.GateVersionProbe},
	"GET /api/v1/me/asks/waiting-count": {Target: "/api/v1/me/asks/waiting-count", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/me/asks/by-session":    {Target: "/api/v1/me/asks/by-session", Statement: apitest.InboxCountsStatement},
	"GET /api/v1/me/answers":            {Target: "/api/v1/me/answers", Statement: apitest.StatementOf(`\bfrom\s+person_answers\b`)},
	"GET /api/v1/me/agreements":         {Target: "/api/v1/me/agreements", Statement: apitest.StatementOf(`\bfrom\s+answer_agreements\s+g\b`)},
	"GET /api/v1/me/github-account": {Target: "/api/v1/me/github-account", Status: http.StatusForbidden,
		FromMemory: "a token names no verified browser principal, so the route refuses it 403 BROWSER_SIGN_IN_REQUIRED having read no account"},
	"GET /api/v1/me/push": {Target: "/api/v1/me/push", Status: http.StatusForbidden,
		FromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/me/push": {Target: "/api/v2/me/push", Status: http.StatusForbidden,
		FromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v1/me/reviews": {Target: "/api/v1/me/reviews", Statement: apitest.StatementOf(`\bfrom\s+artifact_reviews\s+review\b`)},
	"GET /api/v1/projects/{key}/asks/waiting-count": {Target: "/api/v1/projects/$project/asks/waiting-count",
		Statement: apitest.InboxCountsStatement},
	"GET /api/v1/me/replies": {Target: "/api/v1/me/replies?state=inbox", Statement: apitest.StatementOf(`\bfrom\s+user_threads\s+u\b`),
		AlsoStatement: apitest.GateVersionProbe,
		Volatile:      []apitest.VolatileMember{{Path: "as_of", Reason: apitest.ReadTime}}},
	"GET /api/v1/search": {Target: "/api/v1/search?q=drive", Statement: searchEngineReadingStatement,
		Volatile: []apitest.VolatileMember{{Path: "took_ms", Reason: apitest.SearchTook}, {Path: "search_id", Reason: apitest.SearchRecorded}}},
	"GET /api/v1/search/results": {Target: "/api/v1/search/results?q=drive", Statement: searchEngineReadingStatement,
		Volatile: []apitest.VolatileMember{{Path: "took_ms", Reason: apitest.SearchTook}, {Path: "search_id", Reason: apitest.SearchRecorded}}},
	"GET /api/v1/search-records": {Target: "/api/v1/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
		Statement: apitest.StatementOf(`\bfrom\s+search_records\s+r\s+where\b`)},
	"GET /api/v1/search/coverage": {Target: "/api/v1/search/coverage", Statement: apitest.StatementOf(`\bwith\s+deltas\s+as\b`),
		Volatile: []apitest.VolatileMember{
			{Path: "kinds.*.oldest_lacking_seconds", Reason: "how long the oldest item lacking a vector has waited, counted to the moment of the read"},
			{Path: "total.oldest_lacking_seconds", Reason: "the same wait, over every kind"},
		}},
	"GET " + core.GoingCataloguePathForTest:    {Target: core.GoingCataloguePathForTest, FromMemory: "the catalogue is built from the table when it is registered"},
	"GET /api/v1/related-checks":               {Target: "/api/v1/related-checks", Statement: apitest.StatementOf(`\bfrom\s+related_checks\b`)},
	"GET /api/v1/near-copy-checks":             {Target: "/api/v1/near-copy-checks?project=$project", Statement: apitest.StatementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/near-copy-checks/{id}":        {Target: "/api/v1/near-copy-checks/$nearCopy", Statement: apitest.StatementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/going/capability":             {Target: "/api/v1/going/capability", FromMemory: "it answers whether the deployment configured a model"},
	"GET /api/v1/agents":                       {Target: "/api/v1/agents", Statement: apitest.StatementOf(`\ba\.author->>'kind'\s*=\s*'session'`)},
	"GET /api/v1/agents/known":                 {Target: "/api/v1/agents/known?id=$session", Statement: apitest.StatementOf(`\bfrom\s+unnest\(\$1::text\[\]\)\s+with\s+ordinality\s+as\s+asked\b`)},
	"GET /api/v1/agents/states":                {Target: "/api/v1/agents/states?id=$session", Statement: apitest.StatementOf(`\bleft\s+join\s+route_roster\s+r\s+on\s+true\b`)},
	"GET /api/v1/agents/{session_id}/answers":  {Target: "/api/v1/agents/$session/answers?since=$answersSince", Statement: apitest.StatementOf(`\bwith\s+reached_by_destination\s+as\b`)},
	"GET /api/v1/agents/{session_id}/messages": {Target: "/api/v1/agents/$session/messages", Statement: apitest.StatementOf(`\bwith\s+recursive\s+direct_roots\s+as\b`)},
	"GET /api/v1/agents/{session_id}/stream/history": {
		Target:     "/api/v1/agents/$historySession/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		Target:     "/api/v2/agents/" + apitest.PlannerSessionID + "/stream/history?before=probe",
		FromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		Status:     http.StatusServiceUnavailable, ReadOnlyRefused: true,
	},
	"GET /api/v1/agents/{session_id}/artifacts":        {Target: "/api/v1/agents/$session/artifacts", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+session_id\s*=\s*\$1\b`)},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {Target: "/api/v1/agents/$session/artifacts/$fileSlug", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {Target: "/api/v1/agents/$session/artifacts/$fileSlug/versions/1",
		Statement: apitest.StatementOf(`\bselect\s+content,\s*mime,\s*sha256,\s*size\b.*?\bfrom\s+artifact_versions\b`)},
	"GET /api/v1/broadcasts":             {Target: "/api/v1/broadcasts", Statement: apitest.StatementOf(`\bb\.id::text,\s*b\.author,\s*b\.body\b`)},
	"GET /api/v1/broadcasts/{id}":        {Target: "/api/v1/broadcasts/$broadcast", Statement: apitest.StatementOf(`\bfrom\s+broadcasts\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/asks":      {Target: "/api/v1/issues/$issue/asks?thread=1", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)},
	"GET /api/v1/issues/{key}/decisions": {Target: "/api/v1/issues/$issue/decisions", Statement: apitest.StatementOf(`\bfrom\s+decision_keeps\b`)},
	"GET /api/v1/asks/open": {
		Target:    "/api/v1/asks/open?project=$project",
		Statement: apitest.StatementOf(`\bmine\s+as\s*\(\s*select\s+a\.id,`),
		Volatile:  []apitest.VolatileMember{{Path: "as_of", Reason: apitest.ReadTime}, {Path: "asks.*.age_seconds", Reason: "each ask's age, counted to the moment of the read"}},
	},
	"GET /api/v1/asks/{id}":                 {Target: "/api/v1/asks/$ask", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)},
	"GET /api/v1/asks/{id}/followers":       {Target: "/api/v1/asks/$followedAsk/followers", Statement: apitest.StatementOf(`\bfrom\s+ask_followers\s+f\s+where\s+f\.ask_id\s*=\s*any\b`)},
	"GET /api/v1/asks/{id}/rewrites/stream": {Target: "/api/v1/asks/$ask/rewrites/stream", Statement: apitest.AskRewriteDraftRead},
	"GET /api/v2/asks/{id}/rewrites/stream": {Target: "/api/v2/asks/$ask/rewrites/stream", Statement: apitest.AskRewriteDraftRead},
	"GET /api/v1/issues/{key}/comments":     {Target: "/api/v1/issues/$issue/comments", Statement: apitest.StatementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v1/comments/{id}":             {Target: "/api/v1/comments/$comment", Statement: apitest.CommentMentionsAtCutRead},
	"GET /api/v1/comments/{id}/blocks":      {Target: "/api/v1/comments/$comment/blocks", Statement: apitest.StatementOf(`\bleft\s+join\s+comment_block_state\b`)},
	"GET /api/v1/comments/{id}/followers": {Target: "/api/v1/comments/$comment/followers",
		Statement: apitest.StatementOf(`\bjoin\s+comment_thread_follows\s+f\s+on\s+f\.comment_id\s*=\s*r\.id\s+and\s+f\.follows\b`)},
	"GET /api/v1/comments/{id}/history":      {Target: "/api/v1/comments/$correctedComment/history", Statement: apitest.StatementOf(apitest.PostHistoryStatement)},
	"GET /api/v1/artifacts/{id}/asks":        {Target: "/api/v1/artifacts/$guide/asks", Statement: apitest.StatementOf(`\bfrom\s+asks\s+a\b`)},
	"GET /api/v1/artifacts/{id}/comments":    {Target: "/api/v1/artifacts/$guide/comments", Statement: apitest.StatementOf(`\bfrom\s+comments\b`)},
	"GET /api/v1/artifacts/{id}/events":      {Target: "/api/v1/artifacts/$guide/events", Statement: apitest.StatementOf(`\bfrom\s+events\b`)},
	"GET /api/v1/artifacts/{id}/references":  {Target: "/api/v1/artifacts/$spec/references", Statement: apitest.StatementOf(`\bselect\s+e\.to_kind,\s*e\.to_id\b`)},
	"GET /api/v1/artifacts/{id}/subscribers": {Target: "/api/v1/artifacts/$guide/subscribers", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}":             {Target: "/api/v1/artifacts/$notes", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}/reviews":     {Target: "/api/v1/artifacts/$notes/reviews", Statement: apitest.StatementOf(`\bfrom\s+artifact_reviews\s+where\s+artifact_id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}/blocks":      {Target: "/api/v1/artifacts/$spec/blocks", Statement: apitest.StatementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/artifacts/{id}/blocks/{block_id}": {Target: "/api/v1/artifacts/$spec/blocks/$block",
		Statement: apitest.StatementOf(`\bselect\s+h\.version,\s*coalesce\(u\.xmin::text`)},
	"GET /api/v1/artifacts/{id}/text": {Target: "/api/v1/artifacts/$notes/text?blocks=true", Statement: apitest.StatementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/artifacts/{id}/versions/{number}": {Target: "/api/v1/artifacts/$notes/versions/1",
		Statement: apitest.VersionRead},
	"GET /api/v1/artifacts/{id}/changes": {Target: "/api/v1/artifacts/$notes/changes?from=1&to=2",
		Statement: apitest.AccessorVersionRead(`v\.renderer_version`, `any\(\$2::int\[\]\)`)},
	"GET /api/v1/artifacts/{id}/spec-form": {Target: "/api/v1/artifacts/$notes/spec-form?version=1",
		Statement: apitest.AccessorVersionRead(`v\.renderer_version`, `\$2\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}": {Target: "/api/v1/issues/$issue/artifacts/$notesSlug", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text": {Target: "/api/v1/issues/$issue/artifacts/$notesSlug/text",
		Statement: apitest.StatementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks": {Target: "/api/v1/issues/$issue/artifacts/$notesSlug/blocks",
		Statement: apitest.StatementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": {Target: "/api/v1/issues/$issue/artifacts/$notesSlug/versions/2",
		Statement: apitest.VersionRead},
	"GET /api/v1/projects/{key}/artifacts/{slug}": {Target: "/api/v1/projects/$project/artifacts/$guideSlug", Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary": {Target: "/api/v1/projects/$project/artifacts/$guideSlug/summary",
		Statement: apitest.StatementOf(`\bfrom\s+artifacts\s+a\s+left\s+join\s+artifact_deletions\s+ad\s+on\s+ad\.artifact_id\s*=\s*a\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text": {Target: "/api/v1/projects/$project/artifacts/$guideSlug/text",
		Statement: apitest.StatementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": {Target: "/api/v1/projects/$project/artifacts/$guideSlug/versions/1",
		Statement: apitest.VersionRead},
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks": {Target: "/api/v1/projects/$project/artifacts/$guideSlug/blocks",
		Statement: apitest.StatementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/me/state":                 {Target: "/api/v1/me/state", Statement: apitest.StatementOf(`\bfrom\s+user_issue_state\s+where\s+login\b`)},
	"GET /api/v1/me/agents/state":          {Target: "/api/v1/me/agents/state", Statement: apitest.StatementOf(`\bwith\s+recursive\s+direct_roots\s+as\b`)},
	"GET /api/v1/me/documents/{id}/read":   {Target: "/api/v1/me/documents/$notes/read", Statement: apitest.StatementOf(`\bfrom\s+user_document_reads\b`)},
	"GET /api/v1/events/log":               {Target: "/api/v1/events/log?after=0", Statement: apitest.StatementOf(`\bselect\s+e\.id,\s*e\.issue_key,\s*e\.artifact_id::text\b`)},
	"GET /api/v1/credential-requests":      {Target: "/api/v1/credential-requests?approver=me", FromMemory: apitest.NoBroker},
	"GET /api/v1/credential-grants":        {Target: "/api/v1/credential-grants?approver=me", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v1/machine-logins":           {Target: "/api/v1/machine-logins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v1/signins":                  {Target: "/api/v1/signins", FromMemory: apitest.NoBroker, Status: http.StatusNotFound},
	"GET /api/v1/credentials/capabilities": {Target: "/api/v1/credentials/capabilities", FromMemory: apitest.NoBroker},
	"GET /api/v1/artifacts/_test/rooms":    {Target: "/api/v1/artifacts/_test/rooms", FromMemory: apitest.TestHookRead},
	"GET /api/v1/artifacts/_test/room-faults": {Target: "/api/v1/artifacts/_test/room-faults",
		FromMemory: apitest.TestHookRead},
	"GET /api/v1/artifacts/_test/schema-rechecks": {Target: "/api/v1/artifacts/_test/schema-rechecks",
		FromMemory: apitest.TestHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/ask-attributes": {Target: "/api/v1/artifacts/$spec/_test/ask-attributes",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/room-counters": {Target: "/api/v1/artifacts/$spec/_test/room-counters",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/hold-verdicts": {Target: "/api/v1/artifacts/$spec/_test/hold-verdicts",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/yjs-state": {Target: "/api/v1/artifacts/$spec/_test/yjs-state",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/socket-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/socket-pauses/before-token?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/write-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/write-pauses/after-read?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/compaction-pauses/{point}": {Target: "/api/v1/artifacts/$spec/_test/compaction-pauses/after-fold?wait=100ms",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/messages/_test/queued": {Target: "/api/v1/messages/_test/queued", FromMemory: apitest.TestHookRead},
	"GET /api/v1/github/_test/authority": {
		Target:    "/api/v1/github/_test/authority?kind=generation&repository=$githubOwner/$githubRepo",
		Statement: apitest.StatementOf(`\bfrom\s+github_repository_generations\s+where\s+repository\b`),
	},
	"GET /api/v1/issues/_test/task-progress-worker": {Target: "/api/v1/issues/_test/task-progress-worker",
		FromMemory: apitest.DocumentHookRead, Status: http.StatusNotFound},
	"GET /api/v1/_test/read-check/{kind}/{id}": {Target: "/api/v1/_test/read-check/message/$message",
		Statement: apitest.StatementOf(`\bfrom\s+messages\s+m\s+where\s+m\.id\s*=\s*\$1\b`)},
}

var GetRows = sync.OnceValue(func() *http.ServeMux { return GetRowsOf(ReadOnlyTable()) })

func GetRowsOf(table []core.ApiRouteForTest) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range table {
		if route.Method == http.MethodGet {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return mux
}

func drivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
	request.Header.Set(texttrees.Header, "1")
	return request
}

func (w *DriveWorld) BrokerSend(who, token string) apitest.DriveSend {
	return apitest.DriveSend{Who: who, Request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(w.Caller.Presenting(t, http.MethodGet, target, token, nil))
	}}
}

func PersonalSend(who, token string) apitest.DriveSend {
	return apitest.DriveSend{Who: who, Personal: true, Request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}

func (w *DriveWorld) Pairs() [][2]apitest.DriveSend {
	pairs := [][2]apitest.DriveSend{
		{w.BrokerSend("the machine login's narrowed token", w.ReadOnly), w.BrokerSend("its writer", w.Writer)},
		{PersonalSend("P's personal token holding read and person", w.PersonalReadOnly), PersonalSend("P's personal token holding person", w.PersonalWriter)},
	}
	for i := range pairs {
		pairs[i][0].ReadOnly = true
	}
	return pairs
}

func (w *DriveWorld) Calibrate(t *testing.T) {
	t.Helper()
	w.Tracer.Settle(t, "before the calibration row")
	var response *httptest.ResponseRecorder
	statements := w.Tracer.Window(t, "the calibration row", apitest.DriveCalibrationWindow, func() {
		request := drivenRequest(httptest.NewRequest(http.MethodGet, "/api/v1/limits", nil))
		request.Header.Set("Authorization", "Bearer agent-token")
		response = w.Rig.Serve(request)
	})
	if response.Code != http.StatusOK {
		t.Fatalf("the calibration row: GET /api/v1/limits answered %d %s", response.Code, response.Body.String())
	}
	if writes := apitest.WritesIn(statements); len(writes) > 0 {
		t.Fatalf("the calibration window of GET /api/v1/limits under the shared token holds writes %v: a duty of the rig writes while a row is driven, and must be stopped for the drive", writes)
	}
	t.Logf("the calibration window held %d statements and no write", len(statements))
}

func (w *DriveWorld) Precheck(t *testing.T) {
	t.Helper()
	readOnly := w.BrokerSend("the machine login's narrowed token", w.ReadOnly)
	send := func(sender apitest.DriveSend, what, target string) []apitest.DrivenStatement {
		t.Helper()
		w.Tracer.Settle(t, "before "+what)
		var response *httptest.ResponseRecorder
		statements := w.Tracer.Window(t, what, 0, func() { response = w.Rig.Serve(sender.Request(t, w.Fill(t, target))) })
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s", what, target, response.Code, response.Body.String())
		}
		apitest.RequireReadsWrites(t, "", what, statements)
		return statements
	}
	count := func(statements []apitest.DrivenStatement, pattern *regexp.Regexp) (all, unmarked int) {
		for _, statement := range statements {
			if pattern.MatchString(statement.Sql) {
				all++
				if !statement.Marked {
					unmarked++
				}
			}
		}
		return all, unmarked
	}

	untied := w.BrokerSend("a read-only token of a session no request has tied", w.untiedReadOnly)
	tie := send(untied, "the pre-check's first read of a session", "/api/v1/whoami")
	if tied, _ := count(tie, apitest.StatementOf(`\binsert\s+into\s+session_owners\b`)); tied != 1 {
		t.Fatalf("the pre-check's first read of a session made %d inserts into session_owners, want its tie: %v", tied, apitest.WritesIn(tie))
	}

	trees := send(readOnly, "the pre-check's read of a version no other test has shown", "/api/v1/artifacts/$prose/versions/1")
	if stored, _ := count(trees, apitest.StatementOf(`^\s*insert\s+into\s+text_trees\b`)); stored != 1 {
		t.Fatalf("the pre-check's read of a version no other test has shown made %d inserts into text_trees, want one: %v", stored, apitest.WritesIn(trees))
	}

	w.staleRoster(t)
	roster := send(readOnly, "the pre-check's read of a stale roster", "/api/v1/agents")
	upserts, unmarked := count(roster, apitest.StatementOf(`^\s*insert\s+into\s+route_roster\b.*\bon\s+conflict\b`))
	if upserts != 1 || unmarked != 1 {
		t.Fatalf("the pre-check's read of a stale roster made %d upserts of route_roster, %d of them on the server's own context, want one there: %v",
			upserts, unmarked, apitest.WritesIn(roster))
	}

	t.Logf("the pre-check saw a session's tie on its first read, one insert into text_trees and one upsert of route_roster on the server's own context")
	w.staleRoster(t)
}

func (w *DriveWorld) DriveRead(t *testing.T, name string, drive apitest.RowDrive, tally *apitest.DriveTally) {
	t.Helper()
	var checkAnswer func(*testing.T, string, *httptest.ResponseRecorder)
	if drive.ProvenSession {
		checkAnswer = func(t *testing.T, what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			apitest.CheckSignedTaskRead(t, name, apitest.WantStatus(t, what, answer, http.StatusOK), w.taskReportRead)
		}
	}
	if answers := driveAnswers[name]; answers != nil {
		checkAnswer = func(t *testing.T, what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			answers(w, t, what, answer)
		}
	}
	if drive.StepReportTarget != "" {
		t.Run("step report", func(t *testing.T) {
			w.driveReadTarget(t, name, name, drive.StepReportTarget, drive, tally, w.reportRead.RequireReceipt)
		})
		t.Run("task report", func(t *testing.T) {
			w.driveReadTarget(t, name, name, drive.Target, drive, tally, checkAnswer)
		})
	} else {
		w.driveReadTarget(t, name, name, drive.Target, drive, tally, checkAnswer)
	}
	if drive.Plain != nil {
		w.driveReadTarget(t, name, "", drive.Plain.Target, *drive.Plain, tally, nil)
	}
	tally.Rows++
}

var driveAnswers = map[string]func(w *DriveWorld, t *testing.T, what string, answer *httptest.ResponseRecorder){
	"GET /api/v2/issues/{key}/close": (*DriveWorld).requireCloseState,
}

func (w *DriveWorld) requireCloseState(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	want := api.IssueCloseStateForTest{
		Issue: w.Values["issue"],
		State: "open",
		Blockers: []core.IssueCloseBlockerForTest{
			{Rule: apicode.CloseChildOpen.Name(), Keys: []string{w.Values["child"]}, Count: 1},
			{Rule: apicode.CloseCheckPending.Name(), Keys: []string{"k1", "k4"}, Count: 2},
			{Rule: apicode.CloseAskOpen.Name(), Keys: []string{w.Values["openAsk"], w.Values["ask"]}, Count: 2},
		},
	}
	if err := w.Raw.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, want.Issue).Scan(&want.Revision); err != nil {
		t.Fatalf("read the revision of %s: %v", want.Issue, err)
	}
	if got := apitest.DecodeBody[api.IssueCloseStateForTest](t, answer); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the close state is %+v, want %+v", what, got, want)
	}
}

func (w *DriveWorld) driveReadTarget(t *testing.T, name, row, path string, drive apitest.RowDrive, tally *apitest.DriveTally, checkAnswer func(*testing.T, string, *httptest.ResponseRecorder)) {
	t.Helper()
	target := w.Fill(t, path)
	pattern := strings.TrimPrefix(name, http.MethodGet+" ")
	if !apitest.SendsItsRow(GetRows(), pattern, target) {
		t.Fatalf("the filled target %s is no request of %s", target, name)
	}
	status := drive.Status
	if status == 0 {
		status = http.StatusOK
	}
	pairs := w.Pairs()
	if drive.ProvenDaemon {
		pairs = [][2]apitest.DriveSend{w.outsideGrantPair}
	}
	for _, pair := range pairs {
		readOnly, writer := pair[0], pair[1]
		if drive.ProvenSession && readOnly.Personal {
			continue
		}
		what := readOnly.Who + " on " + target
		w.Tracer.Settle(t, "before "+what)
		if readOnly.Personal {
			w.startPersonalPair(t)
		}
		var answer *httptest.ResponseRecorder
		statements := w.Tracer.Window(t, what, 0, func() { answer = w.Rig.Serve(readOnly.Request(t, target)) })
		tally.Windows++
		tally.Statements += len(statements)
		for _, write := range apitest.RequireReadsWrites(t, row, what, statements) {
			tally.Writes[write]++
			if write == "insert text_trees" && !slices.Contains(tally.TreesStored, name) {
				tally.TreesStored = append(tally.TreesStored, name)
			}
		}
		check := apitest.ProofInsert
		if readOnly.Personal {
			check = apitest.AgentTokenLookup
		}
		if !apitest.HoldsStatement(statements, check) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the request's own credential check:\n%s",
				what, check, len(statements), apitest.StatementList(statements))
		}
		status := status
		var refusal apicode.Code
		switch {
		case drive.ProvenDaemon:
			refusal = apicode.RunReportForbidden
		case readOnly.Personal:
			refusal = drive.PersonalRefusal
		}
		if refusal != (apicode.Code{}) {
			status = refusal.Status()
			if apitest.HoldsStatement(statements, drive.Statement) {
				t.Errorf("%s: the route read the requested record before refusing its caller", what)
			}
			if got := apitest.GateRefusalOf(answer).Code; got != refusal.Name() {
				t.Errorf("%s: refused %s, want %s", what, got, refusal.Name())
			}
		} else if drive.Statement != nil && !apitest.HoldsStatement(statements, drive.Statement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's read:\n%s",
				what, drive.Statement, len(statements), apitest.StatementList(statements))
		}
		if drive.AlsoStatement != nil && !apitest.HoldsStatement(statements, drive.AlsoStatement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's additional read:\n%s",
				what, drive.AlsoStatement, len(statements), apitest.StatementList(statements))
		}
		if drive.ProvenDaemon {
			if answer.Code != status {
				t.Errorf("%s: answered %d %s, want %d", what, answer.Code, apitest.CutBody(answer.Body.String()), status)
			}
			var answered *httptest.ResponseRecorder
			what := writer.Who + " on " + target
			statements := w.Tracer.Window(t, what, 0, func() { answered = w.Rig.Serve(writer.Request(t, target)) })
			apitest.RequireReadsWrites(t, row, what, statements)
			for _, query := range []*regexp.Regexp{apitest.ProofInsert, drive.Statement} {
				if !apitest.HoldsStatement(statements, query) {
					t.Errorf("%s: the window holds no statement matching %s:\n%s", what, query, apitest.StatementList(statements))
				}
			}
			apitest.RequireOutsideRosterGrant(t, answered, w.outsideGrant)
			continue
		}
		oracle := writer.Request(t, target)
		var answered *httptest.ResponseRecorder
		if drive.ReadsForWriter {
			what := writer.Who + " on " + target
			apitest.RequireReadsWrites(t, row, what, w.Tracer.Window(t, what, 0, func() { answered = w.Rig.Serve(oracle) }))
		} else {
			oracle = oracle.WithContext(context.WithValue(oracle.Context(), apitest.WritingOracle{}, true))
			answered = w.Rig.Serve(oracle)
			w.Tracer.Settle(t, "after "+writer.Who+" on "+target)
		}
		if drive.ReadOnlyRefused {
			if why := apitest.NotTheGatesRefusal(answer, contracts.DispatchReadOnlyToken, ""); why != "" {
				t.Errorf("%s: %s, want 403 %s", what, why, contracts.DispatchReadOnlyToken)
			}
			if answered.Code != status {
				t.Errorf("%s: writer answered %d %s, want %d", what, answered.Code, apitest.CutBody(answered.Body.String()), status)
			}
			continue
		}
		if answer.Code != status {
			t.Errorf("%s: answered %d %s, want %d", what, answer.Code, apitest.CutBody(answer.Body.String()), status)
		}
		if refusal := apitest.GateRefusalOf(answer).Code; refusal == contracts.DispatchReadOnlyToken || refusal == contracts.DispatchAsOfTokenNotServed {
			t.Errorf("%s: the gate refused a read: %s", what, answer.Body.String())
		}
		if checkAnswer != nil {
			checkAnswer(t, what, answer)
			checkAnswer(t, writer.Who+" on "+target, answered)
		}
		if difference := apitest.AnswerDifference(answer, answered, drive.Volatile, drive.Credential); difference != "" {
			t.Errorf("%s: %s", what, difference)
		}
	}
	if drive.ExpiredLink {
		w.driveExpiredLink(t, target, drive, status)
	}
}

func (w *DriveWorld) driveExpiredLink(t *testing.T, target string, drive apitest.RowDrive, status int) {
	t.Helper()
	what := "P at a browser whose linked GitHub account's token has expired, on " + target
	w.Tracer.Settle(t, "before "+what)
	w.expireLinkedAccount(t)
	request := drivenRequest(apitest.NewDispatchRequest(t, http.MethodGet, target, nil, apitest.DrivePerson))
	var answer *httptest.ResponseRecorder
	statements := w.Tracer.Window(t, what, 0, func() { answer = w.Rig.Serve(request) })
	apitest.RequireReadsWrites(t, "", what, statements)
	for _, want := range []*regexp.Regexp{drive.Statement, apitest.RefreshClaim, apitest.RefreshedPair} {
		if want != nil && !apitest.HoldsStatement(statements, want) {
			t.Errorf("%s: the window holds no statement matching %s among %d:\n%s", what, want, len(statements), apitest.StatementList(statements))
		}
	}
	if answer.Code != status {
		t.Errorf("%s: answered %d %s, want %d", what, answer.Code, apitest.CutBody(answer.Body.String()), status)
	}
}
