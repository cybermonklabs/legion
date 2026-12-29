package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type rowDrive struct {
	target           string
	stepReportTarget string
	statement        *regexp.Regexp
	alsoStatement    *regexp.Regexp
	fromMemory       string
	status           int
	personalRefusal  apicode.Code
	readOnlyRefused  bool
	volatile         []volatileMember
	credential       *credentialAnswer
	provenSession    bool
	provenDaemon     bool
	expiredLink      bool
	stored           string
}

func statementOf(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)` + pattern)
}

const noBroker = "it relays the secrets broker, which this rig does not configure, and answers its no-broker answer from memory"

const testHookRead = "a test hook, it reads this process's memory and no row"

const documentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

const readTime = "the moment the read was answered, which each read takes from its own clock"

const searchTook = "how long the search ran, which each read times on its own clock"

const searchRecorded = "the id of the search's own record, which each search makes afresh"

const postHistoryStatement = `\bleft\s+join\s+lateral\s*\(\s*select\s+id,\s*body,\s*edited_by,\s*edited_at\s+from\s+post_body_history\b`

var projectControllerReadStatement = statementOf(`\bfrom\s+projects\s+p\s+left\s+join\s+project_controllers\b`)

var issueMapReadStatement = statementOf(`\bwith\s+recursive\s+map_subtree\s+as\b`)

func accessorVersionRead(last, number string) *regexp.Regexp {
	return statementOf(`\bselect\s+v\.number,\s*` + regexp.QuoteMeta(versions.TextOf("v")) + `,.*\b` + last +
		`\s+from\s+artifact_versions\s+v\s+where\s+v\.artifact_id\s*=\s*\$1::uuid\s+and\s+v\.number\s*=\s*` + number)
}

var versionRead = accessorVersionRead(`v\.sha256`, `\$2\b`)

var inboxCountsStatement = statementOf(`\bselect\s+coalesce\(a\.author->>'kind',\s*''\)`)

var askRewriteDraftRead = statementOf(`\bfrom\s+ask_rewrites\s+r,\s*lateral\b`)

var searchEngineReadingStatement = statementOf(`\bfrom\s+\(select\s+websearch_to_tsquery\('english',\s*r\.text\)\s+as\s+full,\s*r\.text\s+` +
	`from\s+\(select\s+` + regexp.QuoteMeta(searchWebsearchText) + `\s+as\s+text\)\s+r\)`)

const (
	taskLaunchReadRow        = "GET /api/v2/issues/{key}/runs/{run}/launches/{number}"
	runReportReadRow         = latestReportReadRow
	receiptReadRow           = receiptReportReadRow
	outsideTaskGrantsReadRow = "GET /api/v2/projects/{key}/outside-task-grants"
)

var taskSlotReadStatement = statementOf(`\bfrom\s+workflow_task_slots\s+s\s+left\s+join\s+carried\s+on\s+carried\.task_key\s*=\s*s\.task_key\s+where\s+s\.issue_key\s*=\s*\$1\b`)

const reportReadIssueScope = `\bfrom\s+workflow_run_reports\s+r\b.*\bwhere\s+r\.issue_key\s*=\s*\$1\s+and\s+r\.run_id\s*=\s*\$2\b`

var commentMentionsAtCutRead = statementOf(`\bfrom\s+comment_mentions\s+where\s+comment_id\s*=\s*any\(\$1::uuid\[\]\)\s+and\s+` +
	regexp.QuoteMeta(inboxsql.CommentMentionAtCut) + `\s+union\s+all\s+select\s+ids\.id::text\b`)

var readRowDrives = map[string]rowDrive{
	"GET /api/v1":               {target: "/api/v1", fromMemory: "the route index is built in memory when the table is registered"},
	"GET /api/v1/schema/blocks": {target: "/api/v1/schema/blocks", fromMemory: "the block schema is a constant of the document package"},
	"GET /api/v1/limits":        {target: "/api/v1/limits", fromMemory: "the limits are constants"},
	"GET /api/v1/deploys":       {target: "/api/v1/deploys?repo=$githubOwner/$githubRepo", statement: statementOf(`\bfrom\s+deploys\b`)},
	"GET /api/v1/projects":      {target: "/api/v1/projects", statement: statementOf(`\bcoalesce\(open_asks\.total\b`)},
	"GET /api/v2/legion/admission-blocks": {target: "/api/v2/legion/admission-blocks",
		statement: statementOf(`\bfrom\s+legion_settings\s+s\s+left\s+join\s+legion_current\b`)},
	"GET /api/v1/request-keys/{key}/received": {target: "/api/v1/request-keys/drive-upload/received",
		fromMemory: "it answers this process's count of a body its keyed layer reads now", status: http.StatusNotFound},
	"GET /api/v2/request-keys/{key}/received": {target: "/api/v2/request-keys/drive-upload/received",
		fromMemory: "it answers this process's count of a body its keyed layer reads now", status: http.StatusNotFound},
	"GET /api/v1/projects/{key}/artifacts": {target: "/api/v1/projects/$project/artifacts",
		statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+project_key\s*=\s*\$1\s+and\s+not\s+is_primary\b`)},
	"GET /api/v1/projects/{key}/controller": {
		target:    "/api/v1/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/controller": {
		target:    "/api/v2/projects/$project/controller",
		statement: projectControllerReadStatement,
	},
	"GET /api/v2/projects/{key}/labels": {target: "/api/v2/projects/$project/labels",
		statement: statementOf(`\bfrom\s+issues\s+i\s+cross\s+join\s+lateral\s+unnest\(i\.labels\)`)},
	"GET /api/v2/projects/{key}/rank-order": {target: "/api/v2/projects/$project/rank-order",
		statement: statementOf(`\bselect\s+array\(select\s+key\s+from\s+issues\s+where\s+project_key\s*=\s*\$1\s+and\s+status\s*<>\s*all\(`)},
	outsideTaskGrantsReadRow: {
		target:       "/api/v2/projects/$outsideExecutor/outside-task-grants",
		statement:    statementOf(`\bfrom\s+workflow_task_attempts\s+a\s+join\s+workflow_task_slots\s+t\b.*\bwhere\s+a\.team_project\s*=\s*\$1\b`),
		provenDaemon: true,
	},
	"GET /api/v1/projects/{key}/related": {
		target:    "/api/v1/projects/$relatedProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask",
		statement: statementOf(`\btext_lexemes\s+as\s*\(`),
	},
	"GET /api/v1/github/app-installation/{owner}/{repo}": {target: "/api/v1/github/app-installation/$githubOwner/$githubRepo",
		statement: statementOf(`\bfrom\s+github_rate_limits\s+where\s+scope\b`)},
	"GET /api/v1/repositories/{owner}/{repo}/snippet": {
		target:      "/api/v1/repositories/$githubOwner/$githubRepo/snippet?blob=" + shaOne + "/" + driveSnippetPath + "&from=1&to=2",
		statement:   statementOf(`\bfrom\s+projects\s+p\s+where\s+p\.key\s*=\s*any\(\$1::text\[\]\)\s+and\s+p\.default_repo\s*=\s*\$2::text\b`),
		expiredLink: true,
	},
	"GET /api/v1/settings/architecture-sources":       {target: "/api/v1/settings/architecture-sources", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-sources": {target: "/api/v1/projects/$project/architecture-sources", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-source":  {target: "/api/v1/projects/$project/architecture-source", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture": {target: "/api/v1/projects/$project/architecture",
		statement: statementOf(`\bfrom\s+components\s+c\s+join\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/spec-sources": {target: "/api/v1/projects/$project/spec-sources",
		statement: statementOf(`\bfrom\s+spec_sources\s+where\s+project_key\s*=\s*\$1\s+order\s+by\s+repo\b`)},
	"GET /api/v1/projects/{key}/results": {target: "/api/v1/projects/$project/results?commit=0123456789abcdef0123456789abcdef01234567",
		statement: statementOf(`\bfrom\s+spec_check_results\s+where\s+project_key\b`)},
	"GET /api/v1/projects/{key}/plans": {target: "/api/v1/projects/$project/plans",
		statement: statementOf(`\bwith\s+finished\s+as\b`)},
	"GET /api/v1/settings/project-default-assignees": {target: "/api/v1/settings/project-default-assignees",
		statement: statementOf(`\bselect\s+key,\s*default_assignee\s+from\s+projects\b`)},
	"GET /api/v1/settings/new-issue":           {target: "/api/v1/settings/new-issue", statement: statementOf(`\bfrom\s+new_issue_settings\b`)},
	"GET /api/v1/settings/delivery":            {target: "/api/v1/settings/delivery", statement: statementOf(`\bfrom\s+delivery_settings\b`)},
	"GET /api/v1/projects/{key}/legion/daemon": {target: "/api/v1/projects/$project/legion/daemon", statement: statementOf(`\bfrom\s+legion_settings\s+where\s+project\b`)},
	"GET /api/v1/projects/{key}/legion/board": {target: "/api/v1/projects/$project/legion/board", statement: statementOf(`\bfrom\s+legion_reads\b`),
		volatile: []volatileMember{
			{"computed_at", readTime},
			{"telemetry.window.from", "seven days before the moment of the read, which each read takes from its own clock"},
			{"telemetry.window.to", readTime},
		}},
	"GET /api/v1/projects/{key}/legion/observations": {
		target:    "/api/v1/projects/$project/legion/observations?from=2026-01-01T00:00:00Z&to=2027-01-01T00:00:00Z",
		statement: statementOf(`\bfrom\s+legion_observations\s+where\s+project\b`),
	},
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail": {target: "/api/v1/merge-window/repos/$windowOwner/$windowRepo/tail",
		statement: statementOf(`\bfrom\s+merge_window_queues\s+where\s+repo\s*=\s*\$1\b`),
		volatile:  []volatileMember{{"made_at", readTime}}},
	"GET /api/v2/merge-bot/groups": {target: "/api/v2/merge-bot/groups?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_groups\b`)},
	"GET /api/v2/merge-bot/shadow": {target: "/api/v2/merge-bot/shadow?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_groups\b`), status: http.StatusBadGateway},
	"GET /api/v2/merge-bot/staging": {target: "/api/v2/merge-bot/staging?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_stagings\b`)},
	"GET /api/v2/merge-bot/tree-checks": {target: "/api/v2/merge-bot/tree-checks?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_tree_checks\b`)},
	"GET /api/v2/merge-bot/journal": {target: "/api/v2/merge-bot/journal?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_bot_merges\b`)},
	"GET /api/v1/ci-reconcile/passes": {target: "/api/v1/ci-reconcile/passes", statement: statementOf(`\bci_reconcile_passes\b`)},
	"GET /api/v1/me/agent-tokens":     {target: "/api/v1/me/agent-tokens", statement: statementOf(`\bfrom\s+agent_read_tokens\s+where\s+owner\s*=\s*\$1\b`)},
	"GET /api/v1/users":               {target: "/api/v1/users", statement: statementOf(`\bselect\s+email\s+from\s+people\s+order\s+by\s+email\b`)},
	"GET /api/v1/people":              {target: "/api/v1/people", statement: statementOf(`\bselect\s+name,\s*email\s+from\s+people\s+order\s+by\s+email\b`)},
	"GET /api/v1/people/{login}/nodes": {target: "/api/v1/people/$person/nodes",
		statement: statementOf(`\bjoin\s+comments\s+c\s+on\s+h\.from_kind\b`)},
	"GET /api/v1/whoami": {target: "/api/v1/whoami", fromMemory: "it answers the credential the request resolved", credential: &credentialAnswer{
		reason:  "whoami answers the credential's own scopes: a read-only one's hold read and never approve, its writer's do not hold read",
		members: []string{"scopes"},
		holds:   holdsReadAndNotApprove,
	}},
	"GET /api/v1/dashboard/builds":        {target: "/api/v1/dashboard/builds", statement: statementOf(`\bfrom\s+dashboard_builds\b`)},
	"GET /api/v1/priorities":              {target: "/api/v1/priorities", statement: statementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+state\b`)},
	"GET /api/v1/priorities/{id}/history": {target: "/api/v1/priorities/$priority/history", statement: statementOf(`\bfrom\s+priority_nodes\s+where\s+kind\s*=\s*'priority'\s+and\s+id\b`)},
	"GET /api/v1/issues":                  {target: "/api/v1/issues?project=$project", statement: statementOf(`\bwith\s+recursive\s+advances_originating\s+as\b`)},
	"GET /api/v1/issues/resolve":          {target: "/api/v1/issues/resolve?ref=$issue", statement: statementOf(`\bselect\s+key\s+from\s+issues\s+where\s+key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}":            {target: "/api/v1/issues/$issue", statement: statementOf(`\bfrom\s+design_gates\s+where\s+issue\b`)},
	"GET /api/v1/issues/{key}/map":        {target: "/api/v1/issues/$issue/map", statement: issueMapReadStatement},
	"GET /api/v2/issues/{key}/close":      {target: "/api/v2/issues/$issue/close", statement: statementOf(`\bfrom\s+issue_close_requests\b`)},
	"GET /api/v2/issues/{key}/map":        {target: "/api/v2/issues/$issue/map", statement: issueMapReadStatement},
	"GET /api/v2/issues/{key}/tree": {target: "/api/v2/issues/$issue/tree",
		statement: statementOf(`\bfrom\s+comments\s+c\s+where\s+c\.issue_key\s*=\s*\$1\s+and\s+c\.deleted_at\s+is\s+null`)},
	"GET /api/v2/issues/{key}/workflow": {
		target:        "/api/v2/issues/$workflowIssue/workflow",
		statement:     taskSlotReadStatement,
		alsoStatement: statementOf(`\bfrom\s+workflow_task_pull_requests\s+b\s+where\s+b\.issue_key\s*=\s*\$1\b.*\bleft\s+join\s+merge_window_repositories\s+r\b`),
	},
	taskLaunchReadRow: {
		target:        "/api/v2/issues/$liveLaunchIssue/runs/$liveLaunchRun/launches/1?task=" + readProbeTask,
		statement:     taskSlotReadStatement,
		alsoStatement: statementOf(`\bfrom\s+workflow_run_launches\s+where\s+issue_key\s*=\s*\$1\b`),
		provenSession: true,
	},
	runReportReadRow: {
		target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/report",
		stepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/report",
		statement:        statementOf(reportReadIssueScope + `\s+order\s+by\s+\(r\.state\s*=\s*'historical'\),\s*r\.seq\s+desc\s+limit\s+1\b`),
		provenSession:    true,
	},
	receiptReadRow: {
		target:           "/api/v2/issues/$workflowIssue/runs/$workflowRun/reports/$workflowReceipt",
		stepReportTarget: "/api/v2/issues/$reportIssue/runs/$reportRun/reports/$reportReceipt",
		statement:        statementOf(reportReadIssueScope + `\s+and\s+r\.id\s*=\s*\$3\b`),
		provenSession:    true,
	},
	"GET /api/v1/issues/{key}/summary":    {target: "/api/v1/issues/$issue/summary", statement: statementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`)},
	"GET /api/v1/issues/{key}/events":     {target: "/api/v1/issues/$issue/events", statement: statementOf(`\bselect\s+i\.last_seq,\s*i\.created_at,.*\bfrom\s+issues\s+i\s+where\s+i\.key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/references": {target: "/api/v1/issues/$issue/references", statement: statementOf(regexp.QuoteMeta(refs.ClosureTag))},
	"GET /api/v1/issues/{key}/collaborators": {target: "/api/v1/issues/$issue/collaborators",
		statement: statementOf(`\bselect\s+assignee\s+from\s+issues\s+where\s+key\b`)},
	"GET /api/v1/reference-reads": {
		target: "/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fissues%2F$issue%2Fsummary" +
			"&read=%2Fapi%2Fv1%2Fasks%2F$ask" +
			"&read=%2Fapi%2Fv1%2Fcomments%2F$comment" +
			"&read=%2Fapi%2Fv1%2Freferences%2Fquestions%3Fkind%3Dartifact%26id%3D$spec",
		statement:     statementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`),
		alsoStatement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*\$1\b`),
	},
	"GET /api/v1/references":           {target: "/api/v1/references?to=$issueRef&since=0", statement: statementOf(`\bfrom\s+graph_edges\s+g\b`)},
	"GET /api/v1/references/questions": {target: "/api/v1/references/questions?kind=artifact&id=$spec", statement: statementOf(`\bfrom\s+\(values\s+\(\$1::uuid\)\)\s+d\s+\(id\)`)},
	"GET /api/v1/reference-targets":    {target: "/api/v1/reference-targets?ref=$issueRef&ref=$specRef", statement: statementOf(`\ba\.ref_key,\s*a\.issue_key\b`)},
	"GET /api/v1/block-links":          {target: "/api/v1/block-links?from=$linksRef&to=$specRef", statement: statementOf(`\bblock_refs\b`)},
	"GET /api/v1/lenses":               {target: "/api/v1/lenses?on=$issueRef", statement: statementOf(`\bt\.to_kind\s*=\s*\$1\s+and\s+t\.to_id\s*=\s*\$2\s+and\s+t\.kind\s*=\s*'part_of'\s+and\s+t\.from_kind\s*=\s*'lens'`)},
	"GET /api/v1/issues/{key}/subscribers": {target: "/api/v1/issues/$issue/subscribers",
		statement: statementOf(`\bselect\s+i\.project_key,\s*p\.visibility\s*=\s*'private'\s+from\s+(public\.)?issues\s+i\s+join\s+(public\.)?projects\b`)},
	"GET /api/v1/issues/{key}/artifacts": {target: "/api/v1/issues/$issue/artifacts", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+issue_key\s*=\s*\$1\s+and\s+artifact_deletions\.deleted_at\s+is\s+null\s+and\s+not\s+exists\s*\(\s*select\s+1\s+from\s+artifact_retirements\b`)},
	"GET /api/v1/issues/{key}/results": {target: "/api/v1/issues/$issue/results", statement: statementOf(`\bfrom\s+branch_commits\s+where\s+repo\b`),
		volatile: []volatileMember{
			{"checks.*.compared_with.*.learned_at.at", "the moment the read learned a pull request's head from GitHub, its own clock: the read-only read stores nothing and keeps nothing after its request, so its writer's read asks GitHub again"},
			{"checks.*.results.*.commit_stands.basis.learned_at.at", "the same moment, on the basis each result stands at"},
			{"checks.*.pass_stands.subjects.*.basis.learned_at.at", "the same moment, on the basis each subject's pass stands at"},
		}},
	"GET /api/v1/issues/{key}/coverage":      {target: "/api/v1/issues/$issue/coverage", statement: statementOf(`\bt\.type\s*=\s*'requirement'`)},
	"GET /api/v1/issues/{key}/messages":      {target: "/api/v1/issues/$issue/messages", statement: statementOf(`\bfrom\s+messages\s+where\s+issue_key\s*=\s*\$1\s+and\s+in_reply_to\s+is\s+null\b`)},
	"GET /api/v1/issues/{key}/messages/{id}": {target: "/api/v1/issues/$issue/messages/$message", statement: statementOf(`\bfrom\s+messages\s+where\s+id\s*=\s*\$1\s+and\s+issue_key\s*=\s*\$2\b`)},
	"GET /api/v1/issues/{key}/handoffs":      {target: "/api/v1/issues/$issue/handoffs", statement: statementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+order\s+by\b`)},
	"GET /api/v1/issues/{key}/handoffs/bodies": {target: "/api/v1/issues/$issue/handoffs/bodies?ids=$handoff",
		statement: statementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\s+id\s*=\s*any\b`)},
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest": {target: "/api/v1/issues/$issue/handoffs/$phase/latest",
		statement: statementOf(`\bfrom\s+handoffs\s+where\s+issue_key\s*=\s*\$1\s+and\s+phase\b`)},
	"GET /api/v1/issues/{key}/steps":        {target: "/api/v1/issues/$issue/steps", statement: statementOf(`\bfrom\s+workflow_tuples\s+t\s+join\s+workflow_nodes\s+n\b`)},
	"GET /api/v1/issues/{key}/constraints":  {target: "/api/v1/issues/$issue/constraints", statement: statementOf(`\bt\.to_kind\s*=\s*'issue'\s+and\s+t\.to_id\s*=\s*\$1\s+and\s+t\.kind\s*=\s*'part_of'\s+and\s+t\.from_kind\s*=\s*'constraint'`)},
	"GET /api/v1/issues/{key}/proposed":     {target: "/api/v1/issues/$issue/proposed", statement: statementOf(`\bfrom\s+graph_nodes\s+held\s+where\s+held\.state\s*=\s*'proposed'`)},
	"GET /api/v1/issues/{key}/role-holders": {target: "/api/v1/issues/$issue/role-holders", statement: statementOf(`\bleft\s+join\s+issue_role_session_holders\b`)},
	"GET /api/v1/issues/{key}/legion":       {target: "/api/v1/issues/$issue/legion", statement: statementOf(`\bfrom\s+workflow_tuples\s+part,\s*lateral\b`)},
	"GET /api/v1/handoffs/{id}":             {target: "/api/v1/handoffs/$handoff", statement: statementOf(`\bfrom\s+handoffs\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/messages/{id}":             {target: "/api/v1/messages/$message", statement: statementOf(`\bwith\s+recursive\s+thread\s+as\b`)},
	"GET /api/v1/messages/{id}/blocks":      {target: "/api/v1/messages/$message/blocks", statement: statementOf(`\bfrom\s+messages\s+m\s+left\s+join\s+message_bl`)},
	"GET /api/v1/messages/{id}/history":     {target: "/api/v1/messages/$correctedMessage/history", statement: statementOf(postHistoryStatement)},
	"GET /api/v1/inbox": {target: "/api/v1/inbox", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`),
		alsoStatement: gateVersionProbe},
	"GET /api/v2/me/inbox": {target: "/api/v2/me/inbox", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`),
		alsoStatement: gateVersionProbe},
	"GET /api/v1/me/asks/waiting-count": {target: "/api/v1/me/asks/waiting-count", statement: inboxCountsStatement},
	"GET /api/v1/me/asks/by-session":    {target: "/api/v1/me/asks/by-session", statement: inboxCountsStatement},
	"GET /api/v1/me/answers":            {target: "/api/v1/me/answers", statement: statementOf(`\bwith\s+answered\s+as\b`)},
	"GET /api/v1/me/agreements":         {target: "/api/v1/me/agreements", statement: statementOf(`\bfrom\s+answer_agreements\s+g\b`)},
	"GET /api/v1/me/github-account": {target: "/api/v1/me/github-account", status: http.StatusForbidden,
		fromMemory: "a token names no verified browser principal, so the route refuses it 403 BROWSER_SIGN_IN_REQUIRED having read no account"},
	"GET /api/v1/me/push": {target: "/api/v1/me/push", status: http.StatusForbidden,
		fromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/me/push": {target: "/api/v2/me/push", status: http.StatusForbidden,
		fromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v1/me/reviews": {target: "/api/v1/me/reviews", statement: statementOf(`\bfrom\s+artifact_reviews\s+review\b`)},
	"GET /api/v1/projects/{key}/asks/waiting-count": {target: "/api/v1/projects/$project/asks/waiting-count",
		statement: inboxCountsStatement},
	"GET /api/v1/me/replies": {target: "/api/v1/me/replies?state=inbox", statement: statementOf(`\bfrom\s+user_threads\s+u\b`),
		alsoStatement: gateVersionProbe,
		volatile:      []volatileMember{{"as_of", readTime}}},
	"GET /api/v1/search": {target: "/api/v1/search?q=drive", statement: searchEngineReadingStatement,
		volatile: []volatileMember{{"took_ms", searchTook}, {"search_id", searchRecorded}}},
	"GET /api/v1/search/results": {target: "/api/v1/search/results?q=drive", statement: searchEngineReadingStatement,
		volatile: []volatileMember{{"took_ms", searchTook}, {"search_id", searchRecorded}}},
	"GET /api/v1/search-records": {target: "/api/v1/search-records?real_callers=true&from=2026-01-01T00:00:00Z&to=2026-01-02T00:00:00Z",
		statement: statementOf(`\bfrom\s+search_records\s+r\s+where\b`)},
	"GET /api/v1/search/coverage": {target: "/api/v1/search/coverage", statement: statementOf(`\bwith\s+deltas\s+as\b`),
		volatile: []volatileMember{
			{"kinds.*.oldest_lacking_seconds", "how long the oldest item lacking a vector has waited, counted to the moment of the read"},
			{"total.oldest_lacking_seconds", "the same wait, over every kind"},
		}},
	"GET " + goingCataloguePath:                {target: goingCataloguePath, fromMemory: "the catalogue is built from the table when it is registered"},
	"GET /api/v1/related-checks":               {target: "/api/v1/related-checks", statement: statementOf(`\bfrom\s+related_checks\b`)},
	"GET /api/v1/near-copy-checks":             {target: "/api/v1/near-copy-checks?project=$project", statement: statementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/near-copy-checks/{id}":        {target: "/api/v1/near-copy-checks/$nearCopy", statement: statementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/going/capability":             {target: "/api/v1/going/capability", fromMemory: "it answers whether the deployment configured a model"},
	"GET /api/v1/agents":                       {target: "/api/v1/agents", statement: statementOf(`\ba\.author->>'kind'\s*=\s*'session'`)},
	"GET /api/v1/agents/known":                 {target: "/api/v1/agents/known?id=$session", statement: statementOf(`\bfrom\s+unnest\(\$1::text\[\]\)\s+with\s+ordinality\s+as\s+asked\b`)},
	"GET /api/v1/agents/states":                {target: "/api/v1/agents/states?id=$session", statement: statementOf(`\bleft\s+join\s+route_roster\s+r\s+on\s+true\b`)},
	"GET /api/v1/agents/{session_id}/answers":  {target: "/api/v1/agents/$session/answers?since=$answersSince", statement: statementOf(`\bwith\s+reached_by_destination\s+as\b`)},
	"GET /api/v1/agents/{session_id}/messages": {target: "/api/v1/agents/$session/messages", statement: statementOf(`\bwith\s+recursive\s+direct_roots\s+as\b`)},
	"GET /api/v1/agents/{session_id}/stream/history": {
		target:     "/api/v1/agents/$historySession/stream/history?before=probe",
		fromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		status:     http.StatusServiceUnavailable, readOnlyRefused: true,
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		target:     "/api/v2/agents/" + plannerSessionID + "/stream/history?before=probe",
		fromMemory: "it relays the session's own answer without reading Postgres; this fixture has no relay",
		status:     http.StatusServiceUnavailable, readOnlyRefused: true,
	},
	"GET /api/v1/agents/{session_id}/artifacts":        {target: "/api/v1/agents/$session/artifacts", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+session_id\s*=\s*\$1\b`)},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {target: "/api/v1/agents/$session/artifacts/$fileSlug", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": {target: "/api/v1/agents/$session/artifacts/$fileSlug/versions/1",
		statement: statementOf(`\bselect\s+content,\s*mime,\s*sha256,\s*size\b.*?\bfrom\s+artifact_versions\b`)},
	"GET /api/v1/broadcasts":             {target: "/api/v1/broadcasts", statement: statementOf(`\bb\.id::text,\s*b\.author,\s*b\.body\b`)},
	"GET /api/v1/broadcasts/{id}":        {target: "/api/v1/broadcasts/$broadcast", statement: statementOf(`\bfrom\s+broadcasts\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/asks":      {target: "/api/v1/issues/$issue/asks?thread=1", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*any\b`)},
	"GET /api/v1/issues/{key}/decisions": {target: "/api/v1/issues/$issue/decisions", statement: statementOf(`\bfrom\s+decision_keeps\b`)},
	"GET /api/v1/asks/open": {
		target:    "/api/v1/asks/open?project=$project",
		statement: statementOf(`\bmine\s+as\s*\(\s*select\s+a\.id,`),
		volatile:  []volatileMember{{"as_of", readTime}, {"asks.*.age_seconds", "each ask's age, counted to the moment of the read"}},
	},
	"GET /api/v1/asks/{id}":                 {target: "/api/v1/asks/$ask", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*\$1\b`)},
	"GET /api/v1/asks/{id}/followers":       {target: "/api/v1/asks/$followedAsk/followers", statement: statementOf(`^\s*select\s+a\.issue_key,\s*a\.artifact_id::text\s+from\s+asks\s+a\s+where\s+a\.id\s*=\s*\$1\s*$`)},
	"GET /api/v1/asks/{id}/rewrites/stream": {target: "/api/v1/asks/$ask/rewrites/stream", statement: askRewriteDraftRead},
	"GET /api/v2/asks/{id}/rewrites/stream": {target: "/api/v2/asks/$ask/rewrites/stream", statement: askRewriteDraftRead},
	"GET /api/v1/issues/{key}/comments":     {target: "/api/v1/issues/$issue/comments", statement: statementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v1/comments/{id}":             {target: "/api/v1/comments/$comment", statement: commentMentionsAtCutRead},
	"GET /api/v1/comments/{id}/blocks":      {target: "/api/v1/comments/$comment/blocks", statement: statementOf(`\bleft\s+join\s+comment_block_state\b`)},
	"GET /api/v1/comments/{id}/followers": {target: "/api/v1/comments/$comment/followers",
		statement: statementOf(`\bjoin\s+comment_thread_follows\s+f\s+on\s+f\.comment_id\s*=\s*r\.id\s+and\s+f\.follows\b`)},
	"GET /api/v1/comments/{id}/history":      {target: "/api/v1/comments/$correctedComment/history", statement: statementOf(postHistoryStatement)},
	"GET /api/v1/artifacts/{id}/asks":        {target: "/api/v1/artifacts/$guide/asks", statement: statementOf(`\bfrom\s+asks\s+a\b`)},
	"GET /api/v1/artifacts/{id}/comments":    {target: "/api/v1/artifacts/$guide/comments", statement: statementOf(`\bfrom\s+comments\b`)},
	"GET /api/v1/artifacts/{id}/events":      {target: "/api/v1/artifacts/$guide/events", statement: statementOf(`\bfrom\s+events\b`)},
	"GET /api/v1/artifacts/{id}/references":  {target: "/api/v1/artifacts/$spec/references", statement: statementOf(`\bselect\s+e\.to_kind,\s*e\.to_id\b`)},
	"GET /api/v1/artifacts/{id}/subscribers": {target: "/api/v1/artifacts/$guide/subscribers", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}":             {target: "/api/v1/artifacts/$notes", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}/reviews":     {target: "/api/v1/artifacts/$notes/reviews", statement: statementOf(`\bfrom\s+artifact_reviews\s+where\s+artifact_id\s*=\s*\$1\b`)},
	"GET /api/v1/artifacts/{id}/blocks":      {target: "/api/v1/artifacts/$spec/blocks", statement: statementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/artifacts/{id}/blocks/{block_id}": {target: "/api/v1/artifacts/$spec/blocks/$block",
		statement: statementOf(`\bselect\s+h\.version,\s*coalesce\(u\.xmin::text`)},
	"GET /api/v1/artifacts/{id}/text": {target: "/api/v1/artifacts/$notes/text?blocks=true", statement: statementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/artifacts/{id}/versions/{number}": {target: "/api/v1/artifacts/$notes/versions/1",
		statement: versionRead},
	"GET /api/v1/artifacts/{id}/changes": {target: "/api/v1/artifacts/$notes/changes?from=1&to=2",
		statement: accessorVersionRead(`v\.renderer_version`, `any\(\$2::int\[\]\)`)},
	"GET /api/v1/artifacts/{id}/spec-form": {target: "/api/v1/artifacts/$notes/spec-form?version=1",
		statement: accessorVersionRead(`v\.renderer_version`, `\$2\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}": {target: "/api/v1/issues/$issue/artifacts/$notesSlug", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text": {target: "/api/v1/issues/$issue/artifacts/$notesSlug/text",
		statement: statementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks": {target: "/api/v1/issues/$issue/artifacts/$notesSlug/blocks",
		statement: statementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": {target: "/api/v1/issues/$issue/artifacts/$notesSlug/versions/2",
		statement: versionRead},
	"GET /api/v1/projects/{key}/artifacts/{slug}": {target: "/api/v1/projects/$project/artifacts/$guideSlug", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary": {target: "/api/v1/projects/$project/artifacts/$guideSlug/summary",
		statement: statementOf(`\bfrom\s+artifacts\s+a\s+left\s+join\s+artifact_deletions\s+ad\s+on\s+ad\.artifact_id\s*=\s*a\.id\s+where\s+ref_key\s*=\s*\$1\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text": {target: "/api/v1/projects/$project/artifacts/$guideSlug/text",
		statement: statementOf(`\bselect\s+max\(number\)\s+from\s+artifact_versions\b`)},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": {target: "/api/v1/projects/$project/artifacts/$guideSlug/versions/1",
		statement: versionRead},
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks": {target: "/api/v1/projects/$project/artifacts/$guideSlug/blocks",
		statement: statementOf(`\bselect\s+anchor_block_id,\s*count\(\*\)`)},
	"GET /api/v1/me/state":                 {target: "/api/v1/me/state", statement: statementOf(`\bfrom\s+user_issue_state\s+where\s+login\b`)},
	"GET /api/v1/me/agents/state":          {target: "/api/v1/me/agents/state", statement: statementOf(`\bwith\s+recursive\s+direct_roots\s+as\b`)},
	"GET /api/v1/me/documents/{id}/read":   {target: "/api/v1/me/documents/$notes/read", statement: statementOf(`\bfrom\s+user_document_reads\b`)},
	"GET /api/v1/events/log":               {target: "/api/v1/events/log?after=0", statement: statementOf(`\bselect\s+e\.id,\s*e\.issue_key,\s*e\.artifact_id::text\b`)},
	"GET /api/v1/credential-requests":      {target: "/api/v1/credential-requests?approver=me", fromMemory: noBroker},
	"GET /api/v1/credential-grants":        {target: "/api/v1/credential-grants?approver=me", fromMemory: noBroker, status: http.StatusNotFound},
	"GET /api/v1/machine-logins":           {target: "/api/v1/machine-logins", fromMemory: noBroker, status: http.StatusNotFound},
	"GET /api/v1/signins":                  {target: "/api/v1/signins", fromMemory: noBroker, status: http.StatusNotFound},
	"GET /api/v1/credentials/capabilities": {target: "/api/v1/credentials/capabilities", fromMemory: noBroker},
	"GET /api/v1/artifacts/_test/rooms":    {target: "/api/v1/artifacts/_test/rooms", fromMemory: testHookRead},
	"GET /api/v1/artifacts/_test/schema-rechecks": {target: "/api/v1/artifacts/_test/schema-rechecks",
		fromMemory: testHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/ask-attributes": {target: "/api/v1/artifacts/$spec/_test/ask-attributes",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/room-counters": {target: "/api/v1/artifacts/$spec/_test/room-counters",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/hold-verdicts": {target: "/api/v1/artifacts/$spec/_test/hold-verdicts",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/yjs-state": {target: "/api/v1/artifacts/$spec/_test/yjs-state",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/socket-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/socket-pauses/before-token?wait=100ms",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/artifacts/{id}/_test/write-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/write-pauses/after-read?wait=100ms",
		fromMemory: documentHookRead, status: http.StatusNotFound},
	"GET /api/v1/messages/_test/queued": {target: "/api/v1/messages/_test/queued", fromMemory: testHookRead},
	"GET /api/v1/github/_test/authority": {
		target:    "/api/v1/github/_test/authority?kind=generation&repository=$githubOwner/$githubRepo",
		statement: statementOf(`\bfrom\s+github_repository_generations\s+where\s+repository\b`),
	},
	"GET /api/v1/issues/_test/task-progress-worker": {target: "/api/v1/issues/_test/task-progress-worker",
		fromMemory: documentHookRead, status: http.StatusNotFound},
}

var getWriteDrives = map[string]rowDrive{
	"GET /api/v1/agents/pods": {
		target:    "/api/v1/agents/pods?id=" + driveSession,
		statement: statementOf(`\binsert\s+into\s+podview_metric_cache\b`),
		stored:    "select count(*) from podview_metric_cache where session_id = '" + driveSession + "'",
	},
	"GET /api/v2/going-requests/{id}/stream": {
		target: "/api/v2/going-requests/$going/stream",
		stored: "select count(*) from going_events where request_id = '$going'::uuid",
	},
}

func holdsReadAndNotApprove(answer map[string]any) string {
	scopes, _ := answer["scopes"].([]any)
	if !slices.Contains(scopes, any(model.ScopeRead)) || slices.Contains(scopes, any(model.ScopeApprove)) {
		return fmt.Sprintf("its scopes are %v, want read among them and never approve", scopes)
	}
	return ""
}

var getRows = sync.OnceValue(func() *http.ServeMux { return getRowsOf(readOnlyTable()) })

func getRowsOf(table []apiRoute) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range table {
		if route.Method == http.MethodGet {
			mux.HandleFunc(route.Method+" "+route.Pattern, func(http.ResponseWriter, *http.Request) {})
		}
	}
	return mux
}

func sendsItsRow(rows *http.ServeMux, pattern, target string) bool {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return false
	}
	_, matched := rows.Handler(request)
	return matched == http.MethodGet+" "+pattern
}

const driveRowsVariable = "DISPATCH_READ_DRIVE_ROWS"

// drivenRows is every GET row of class in the table's order, with its drive. It fails t where a row
// has no drive in either registry.
func drivenRows(t *testing.T, class readWrites) ([]string, map[string]rowDrive) {
	t.Helper()
	var rows, missing []string
	drives := map[string]rowDrive{}
	for _, route := range readOnlyTable() {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet || route.Read.Writes != class {
			continue
		}
		drive, ok := readRowDrives[name]
		if !ok {
			drive, ok = getWriteDrives[name]
		}
		if !ok {
			missing = append(missing, name)
			continue
		}
		rows = append(rows, name)
		drives[name] = drive
	}
	if len(missing) != 0 {
		sort.Strings(missing)
		t.Fatalf("read rows of this class with no drive in either registry: %v", missing)
	}
	if len(rows) == 0 {
		t.Fatal("no row to drive")
	}
	return rows, drives
}

// driveRowsNamed is the set of rows DISPATCH_READ_DRIVE_ROWS names, or nil where it names none. It
// fails t where it names a row drives does not hold. The drive deals every row first and narrows
// each part to the named rows after, so a named row runs in the part and world it runs in unnamed.
func driveRowsNamed(t *testing.T, drives map[string]rowDrive) map[string]bool {
	t.Helper()
	var named map[string]bool
	var unknown []string
	for name := range strings.SplitSeq(os.Getenv(driveRowsVariable), ",") {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if named == nil {
			named = map[string]bool{}
		}
		named[name] = true
		if _, driven := drives[name]; !driven {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		t.Fatalf("%s names %v, which are no rows of the class this test drives", driveRowsVariable, unknown)
	}
	return named
}

type driveSend struct {
	who      string
	personal bool
	readOnly bool
	request  func(t *testing.T, target string) *http.Request
}

func drivenRequest(request *http.Request) *http.Request {
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	request.Header.Set(displayTreesHeader, "1")
	return request
}

func (w *driveWorld) brokerSend(who, token string) driveSend {
	return driveSend{who: who, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(w.caller.presenting(t, http.MethodGet, target, token, nil))
	}}
}

func personalSend(who, token string) driveSend {
	return driveSend{who: who, personal: true, request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(brokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, ""))
	}}
}

func (w *driveWorld) pairs() [][2]driveSend {
	pairs := [][2]driveSend{
		{w.brokerSend("the machine login's narrowed token", w.readOnly), w.brokerSend("its writer", w.writer)},
		{personalSend("P's personal token holding read and person", w.personalReadOnly), personalSend("P's personal token holding person", w.personalWriter)},
	}
	for i := range pairs {
		pairs[i][0].readOnly = true
	}
	return pairs
}

type driveTally struct {
	rows, windows, statements int
	writes                    map[string]int
	treesStored               []string
}

var proofInsert = statementOf(`^\s*insert\s+into\s+dpop_proofs\b`)

var (
	refreshClaim  = statementOf(`^\s*update\s+github_connections\s+set\s+refresh_claimant\s*=\s*\$\d+::uuid`)
	refreshedPair = statementOf(`^\s*update\s+github_connections\s+set\s+access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=`)
)

// TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart1 to Part8: every read row of the table
// (readWritesNothing), sent on a seeded store (newDriveWorld) by two pairs of credentials, each
// a read-only credential and its writer: the golden file's answer of a machine login's narrowed
// token (read-person, P, session S) and the same answer with the project scope person and no
// read; and P's personal token holding read and person, and P's holding person. In each pair the
// read-only credential is sent first, so nothing its writer writes is what the read-only request
// read. The exact launch and report routes use the machine-login pair alone, since personal
// tokens prove no session. Each report row drives both a step report and a task report in
// separate windows. Both credentials must return the seeded receipt, or, on the launch row,
// confirm that the bound launch of a second task, confirmed with no report, is eligible. The
// outside-task grants route refuses the narrowed credential of the executing project's daemon
// session and reads the grant with its legion-status credential.
// Before the personal pair, P's read-only token is left with no last use and P's writer with one
// staged past the run (startPersonalPair, runLeft): the read-only request makes its last-use
// write where the server sent none in the minute, under both answers, and the writer's request
// makes none however late in the run, so no row checks agentTokenUse's minute.
//
// A tracer on the whole pool the server and the broker-token verifier share records every
// statement on any context (poolStatements), and each read-only request is sent in a window: it
// opens before the request and closes only after its read stages, statistics refreshes, roster
// fetches, startup marker and detached writes have completed. The window waits for that work with
// no bound of its own, so work that never completes fails the row where every wait of the test
// gives up, at the test binary's deadline less the margin. The window must hold no write a read
// may not make (readMayWrite), wherever it ran; it must hold the request's own credential check,
// the insert that spends the broker token's proof or the lookup of the personal token; and it
// must hold the statement the row's drive names, unless the drive says why the handler reads from
// memory. Each read-only answer must equal its writer's, status and body, but for the members the
// row's drive lists as volatile, each with its reason, and but for a row whose answer describes
// the credential (whoami), whose credential's members are held to the read-only credential's own
// answer.
//
// A row whose drive names expiredLink, each snippet row, is sent once more after its pairs, in a
// window of its own: by P at a browser holding a verified principal (drivePrincipal) whose linked
// GitHub account's access token has expired (expireLinkedAccount), which the read refreshes
// through the stand-in's token endpoint. No read-only token reaches that refresh, so the answer is
// held to its status alone; the window must hold no write a read may not make, the statement the
// row's drive names, and the refresh's claim of the connection and the rotated pair it writes
// (refreshClaim, refreshedPair), so a refresh that wrote nothing fails the row.
//
// The rows are dealt to the worlds of eight top-level tests, Part1 to Part8 (driveParts), three
// worlds to a part (driveWorlds), so no one test sends them all: by each row's measured seconds
// on a hosted runner (driveSecondsPath, driveDeal), so each heavy row is driven alone in its world
// and the light rows fill the other worlds to even loads. Each part knows its place from its name
// among the parts (driveReadTests, testPartOf), deals every row of the table and fails where the
// deal leaves a row out, deals it twice or names a row of no table (dealProblems), so the parts
// drive every row between them, each once. Each world is a store cloned from the seeded template,
// with a server and a tracer of its own (newDriveWorld). The worlds run at once, beside each
// other inside the part's own -parallel slot, and each sends its rows one after another in the
// table's order, so a window reads its own world's pool alone and holds no statement of a row
// another world sends beside it.
// The rows a part's worlds drove are held to the rows dealt to the part.
// Statements between windows are checked too. Each world finishes with an observation from its
// last row until every world of its part has driven its rows, and two seconds more, so an
// unregistered worker cannot escape by writing between requests or after the last response.
// Such a failure may name the following row or the end of the world, rather than the row that
// started the worker.
// The writing-token oracle's own context and its descendants are exempt from gap policy, as in
// the base test: a writing results read may persist metadata. Unmarked work is never exempt,
// including an unregistered worker that writes while the oracle is serving.
//
// In each world, before its first row, a calibration window, GET /api/v1/limits under the
// deployment's shared token, joins known workers and observes two more seconds for an unknown
// background writer. It must hold no write. Then the pre-check must see, in its own windows, the
// insert into session_owners that ties a session to its person (a read-only token's first read of
// a session no request has tied), an insert into text_trees (the first read of a version no other
// test or world has shown), one upsert of route_roster on the server's own context (a read of a
// stale roster), and the term statistics refresh a related read starts on the server's own
// context, so a tracer that sees nothing, or sees the request's own context alone, fails before
// any row, and each window holds its writes to the closed list (readMayWrite).
//
// DISPATCH_READ_DRIVE_ROWS narrows the run to the rows it names, separated by commas (each
// "GET <pattern>"); unset, every read row runs. A part dealt none of the rows it names skips; in
// each other part the calibration and the pre-check run either way.
// If these tests fail because they are brittle, delete them.
func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart1(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart2(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart3(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart4(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart5(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart6(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart7(t *testing.T) {
	driveReadPart(t)
}

func TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart8(t *testing.T) {
	driveReadPart(t)
}

// driveReadTests is the drive's parts in their order, which testPartOf holds to driveParts.
func driveReadTests() []func(*testing.T) {
	return []func(*testing.T){
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart1,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart2,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart3,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart4,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart5,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart6,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart7,
		TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriterPart8,
	}
}

// testPartOf is the place, from 0, of the running test t among tests, the top-level tests that
// run a case's parts in order. It fails t unless there are parts tests, each named for its place
// (<case>Part1, <case>Part2, ...) after one case, and t is one of them: so every part runs as a
// test, and a test runs the part its name says.
func testPartOf(t *testing.T, parts int, tests []func(*testing.T)) int {
	t.Helper()
	if len(tests) != parts {
		t.Fatalf("%d tests run the %d parts of %s's case", len(tests), parts, t.Name())
	}
	part, base := -1, ""
	for at, test := range tests {
		name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
		name = name[strings.LastIndex(name, ".")+1:]
		suffix := fmt.Sprintf("Part%d", at+1)
		if !strings.HasSuffix(name, suffix) || at > 0 && strings.TrimSuffix(name, suffix) != base {
			t.Fatalf("the test in place %d of %s's parts is %s, want %sPart%d", at+1, t.Name(), name, base, at+1)
		}
		base = strings.TrimSuffix(name, suffix)
		if name == t.Name() {
			part = at
		}
	}
	if part < 0 {
		t.Fatalf("%s is none of the %d parts of %s", t.Name(), parts, base)
	}
	return part
}

// driveParts is the number of top-level tests the read rows are dealt to. Each part is a test of
// its own, so the case cap holds each part, and each part pays its own template, worlds,
// calibration and pre-check: about ten seconds on a hosted runner, mostly waits, so each part's
// rows must fit in what the cap leaves.
const driveParts = 8

// driveWorlds is the number of worlds each part deals its rows to. Each world sends its rows
// serially, beside the part's other worlds; each world costs its own clone, server, calibration
// and pre-check.
const driveWorlds = 3

// driveSecondsPath holds each read row's seconds on a hosted runner: the median of the row's
// subtest seconds in the hosted runs of the drive in parts that INFRA-9347's pull request names.
// driveDeal weighs the rows by it.
const driveSecondsPath = "testdata/read_drive_seconds.tsv"

// driveLane is the place in the drive's deal (driveDeal) of world world of part part. The deal's
// first driveParts places are the parts' first worlds, so the heaviest rows, dealt first, go to
// different parts.
func driveLane(part, world int) int {
	return world*driveParts + part
}

func driveLaneName(lane int) string {
	return fmt.Sprintf("world %d of %d of part %d of %d", lane/driveParts+1, driveWorlds, lane%driveParts+1, driveParts)
}

// driveDeal deals the read rows (drivenRows) to the worlds of the parts by their measured seconds
// (dealBySeconds): lane driveLane(part, world) holds the rows world world of part part drives, in
// the table's order.
func driveDeal(rows []string, seconds rowSeconds) [][]string {
	return dealBySeconds(rows, driveParts*driveWorlds, seconds.weigh(rows))
}

func driveReadPart(t *testing.T) {
	t.Parallel()
	part := testPartOf(t, driveParts, driveReadTests())
	all, drives := drivenRows(t, readWritesNothing)
	seconds := readRowSeconds(t, driveSecondsPath)
	logUnusedSeconds(t, driveSecondsPath, seconds, all)
	dealt := driveDeal(all, seconds)
	if problems := dealProblems(all, dealt, driveParts*driveWorlds, driveLaneName); len(problems) != 0 {
		t.Fatalf("the deal of the table's %d read rows to the worlds of the %d parts: %s", len(all), driveParts, strings.Join(problems, "; "))
	}
	named := driveRowsNamed(t, drives)
	// lanes holds the rows of each world that drives any, and dealtWorld each such world's place
	// in the deal, so a world keeps its name where the row filter leaves another world no row.
	var lanes [][]string
	var dealtWorld []int
	rows := 0
	for world := range driveWorlds {
		var lane []string
		for _, name := range dealt[driveLane(part, world)] {
			if named == nil || named[name] {
				lane = append(lane, name)
			}
		}
		if len(lane) > 0 {
			lanes = append(lanes, lane)
			dealtWorld = append(dealtWorld, world)
			rows += len(lane)
		}
	}
	if rows == 0 {
		if named != nil {
			t.Skipf("%s names none of the rows dealt to part %d of %d", driveRowsVariable, part+1, driveParts)
		}
		t.Fatalf("part %d of %d is dealt none of the %d read rows", part+1, driveParts, len(all))
	}
	// Each world opens its store inside its own subtest, which skips there with no test database;
	// the part skips first, so the count of the rows its worlds drove holds only where they ran.
	storetest.SkipWithoutDatabase(t)
	worlds := len(lanes)
	driven := make([]int, worlds)
	// Each world's last observation runs from its last row until every world of the part has
	// driven its rows, and then driveCalibrationWindow more, so a world that ends its rows first
	// watches its pool for as long as the part runs. A world that ends early, on a failure, is
	// counted as done, so no other world waits for it.
	var rowsDriven sync.WaitGroup
	rowsDriven.Add(worlds)
	t.Run("worlds", func(t *testing.T) {
		var running sync.WaitGroup
		for first := range worlds {
			running.Go(func() {
				done := sync.OnceFunc(rowsDriven.Done)
				defer done()
				t.Run(fmt.Sprintf("world %d of %d", dealtWorld[first]+1, driveWorlds), func(t *testing.T) {
					world := newDriveWorld(t)
					world.calibrate(t)
					world.precheck(t)
					tally := driveTally{writes: map[string]int{}}
					for _, name := range lanes[first] {
						started := time.Now()
						t.Run(name, func(t *testing.T) {
							world.driveRead(t, name, drives[name], &tally)
						})
						logRowSeconds(t, driveSecondsPath, name, time.Since(started))
					}
					done()
					tail := world.tracer.window(t, "after the part's last row", driveCalibrationWindow, rowsDriven.Wait)
					requireReadsWrites(t, "after the part's last row", nonOracleStatements(tail))
					writes := make([]string, 0, len(tally.writes))
					for _, write := range slices.Sorted(maps.Keys(tally.writes)) {
						writes = append(writes, fmt.Sprintf("%s ×%d", write, tally.writes[write]))
					}
					t.Logf("drove %d read rows in %d read-only windows holding %d statements; their writes: %s; the rows whose read-only request stored a tree: %v",
						tally.rows, tally.windows, tally.statements, strings.Join(writes, ", "), tally.treesStored)
					driven[first] = tally.rows
				})
			})
		}
		running.Wait()
	})
	total := 0
	for _, count := range driven {
		total += count
	}
	if total != rows {
		t.Fatalf("the %d worlds of part %d drove %d read rows, want every one of the %d dealt to it of the table's %d", worlds, part+1, total, rows, len(all))
	}
	t.Logf("the %d worlds of part %d of %d drove every one of the %d read rows dealt to it, of the table's %d", worlds, part+1, driveParts, rows, len(all))
}

func (w *driveWorld) calibrate(t *testing.T) {
	t.Helper()
	w.tracer.settle(t, "before the calibration row")
	var response *httptest.ResponseRecorder
	statements := w.tracer.window(t, "the calibration row", driveCalibrationWindow, func() {
		request := drivenRequest(httptest.NewRequest(http.MethodGet, "/api/v1/limits", nil))
		request.Header.Set("Authorization", "Bearer agent-token")
		response = w.rig.serve(request)
	})
	if response.Code != http.StatusOK {
		t.Fatalf("the calibration row: GET /api/v1/limits answered %d %s", response.Code, response.Body.String())
	}
	if writes := writesIn(statements); len(writes) > 0 {
		t.Fatalf("the calibration window of GET /api/v1/limits under the shared token holds writes %v: a duty of the rig writes while a row is driven, and must be stopped for the drive", writes)
	}
	t.Logf("the calibration window held %d statements and no write", len(statements))
}

func (w *driveWorld) precheck(t *testing.T) {
	t.Helper()
	readOnly := w.brokerSend("the machine login's narrowed token", w.readOnly)
	send := func(sender driveSend, what, target string) []drivenStatement {
		t.Helper()
		w.tracer.settle(t, "before "+what)
		var response *httptest.ResponseRecorder
		statements := w.tracer.window(t, what, 0, func() { response = w.rig.serve(sender.request(t, w.fill(t, target))) })
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s", what, target, response.Code, response.Body.String())
		}
		requireReadsWrites(t, what, statements)
		return statements
	}
	count := func(statements []drivenStatement, pattern *regexp.Regexp) (all, unmarked int) {
		for _, statement := range statements {
			if pattern.MatchString(statement.sql) {
				all++
				if !statement.marked {
					unmarked++
				}
			}
		}
		return all, unmarked
	}

	// The tie statement inserts only where no row ties the pair yet, and a server whose session
	// cache is cold sends it either way, so the pair's row, read outside the traced pool, shows
	// the read tied a session that no seed or template tied before it.
	ties := func() int {
		t.Helper()
		var rows int
		if err := w.raw.Pool.QueryRow(context.Background(), `select count(*) from session_owners where session_id = $1 and login = $2`,
			driveUntiedSession, drivePerson).Scan(&rows); err != nil {
			t.Fatalf("count the ties of session %s to %s: %v", driveUntiedSession, drivePerson, err)
		}
		return rows
	}
	if before := ties(); before != 0 {
		t.Fatalf("before the pre-check's first read of a session, %d rows tie session %s to %s, want none", before, driveUntiedSession, drivePerson)
	}
	untied := w.brokerSend("a read-only token of a session no request has tied", w.untiedReadOnly)
	tie := send(untied, "the pre-check's first read of a session", "/api/v1/whoami")
	if tied, _ := count(tie, statementOf(`\binsert\s+into\s+session_owners\b`)); tied != 1 {
		t.Fatalf("the pre-check's first read of a session made %d inserts into session_owners, want its tie: %v", tied, writesIn(tie))
	}
	if after := ties(); after != 1 {
		t.Fatalf("after the pre-check's first read of a session, %d rows tie session %s to %s, want its tie", after, driveUntiedSession, drivePerson)
	}

	trees := send(readOnly, "the pre-check's read of a version no other test has shown", "/api/v1/artifacts/$prose/versions/1")
	if stored, _ := count(trees, statementOf(`^\s*insert\s+into\s+text_trees\b`)); stored != 1 {
		t.Fatalf("the pre-check's read of a version no other test has shown made %d inserts into text_trees, want one: %v", stored, writesIn(trees))
	}

	w.staleRoster(t)
	roster := send(readOnly, "the pre-check's read of a stale roster", "/api/v1/agents")
	upserts, unmarked := count(roster, statementOf(`^\s*insert\s+into\s+route_roster\b.*\bon\s+conflict\b`))
	if upserts != 1 || unmarked != 1 {
		t.Fatalf("the pre-check's read of a stale roster made %d upserts of route_roster, %d of them on the server's own context, want one there: %v",
			upserts, unmarked, writesIn(roster))
	}

	related := send(readOnly, "the pre-check's related read of a project with no term statistics",
		"/api/v1/projects/$precheckProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask")
	totals, unmarked := count(related, statementOf(`\b(insert\s+into|update)\s+search_term_totals\b`))
	if totals == 0 || unmarked != totals {
		t.Fatalf("the pre-check's related read made %d writes of search_term_totals, %d of them on the server's own context, want the refresh's, all there: %v",
			totals, unmarked, writesIn(related))
	}
	t.Logf("the pre-check saw a session's tie on its first read, one insert into text_trees, one upsert of route_roster on the server's own context, and %d writes of search_term_totals there", totals)
	w.staleRoster(t)
}

func (w *driveWorld) driveRead(t *testing.T, name string, drive rowDrive, tally *driveTally) {
	t.Helper()
	var checkAnswer func(*testing.T, string, *httptest.ResponseRecorder)
	if drive.provenSession {
		checkAnswer = func(t *testing.T, what string, answer *httptest.ResponseRecorder) {
			t.Helper()
			checkSignedTaskRead(t, name, wantStatus(t, what, answer, http.StatusOK), w.taskReportRead)
		}
	}
	if drive.stepReportTarget != "" {
		t.Run("step report", func(t *testing.T) {
			w.driveReadTarget(t, name, drive.stepReportTarget, drive, tally, w.reportRead.requireReceipt)
		})
		t.Run("task report", func(t *testing.T) {
			w.driveReadTarget(t, name, drive.target, drive, tally, checkAnswer)
		})
	} else {
		w.driveReadTarget(t, name, drive.target, drive, tally, checkAnswer)
	}
	tally.rows++
}

func (w *driveWorld) driveReadTarget(t *testing.T, name, path string, drive rowDrive, tally *driveTally, checkAnswer func(*testing.T, string, *httptest.ResponseRecorder)) {
	t.Helper()
	target := w.fill(t, path)
	pattern := strings.TrimPrefix(name, http.MethodGet+" ")
	if !sendsItsRow(getRows(), pattern, target) {
		t.Fatalf("the filled target %s is no request of %s", target, name)
	}
	status := drive.status
	if status == 0 {
		status = http.StatusOK
	}
	pairs := w.pairs()
	if drive.provenDaemon {
		pairs = [][2]driveSend{w.outsideGrantPair}
	}
	for _, pair := range pairs {
		readOnly, writer := pair[0], pair[1]
		if drive.provenSession && readOnly.personal {
			continue
		}
		what := readOnly.who + " on " + target
		w.tracer.settle(t, "before "+what)
		if readOnly.personal {
			w.startPersonalPair(t)
		}
		var answer *httptest.ResponseRecorder
		statements := w.tracer.window(t, what, 0, func() { answer = w.rig.serve(readOnly.request(t, target)) })
		tally.windows++
		tally.statements += len(statements)
		for _, write := range requireReadsWrites(t, what, statements) {
			tally.writes[write]++
			if write == "insert text_trees" && !slices.Contains(tally.treesStored, name) {
				tally.treesStored = append(tally.treesStored, name)
			}
		}
		check := proofInsert
		if readOnly.personal {
			check = agentTokenLookup
		}
		if !holdsStatement(statements, check) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the request's own credential check:\n%s",
				what, check, len(statements), statementList(statements))
		}
		status := status
		var refusal apicode.Code
		switch {
		case drive.provenDaemon:
			refusal = apicode.RunReportForbidden
		case readOnly.personal:
			refusal = drive.personalRefusal
		}
		if refusal != (apicode.Code{}) {
			status = refusal.Status()
			if holdsStatement(statements, drive.statement) {
				t.Errorf("%s: the route read the requested record before refusing its caller", what)
			}
			if got := gateRefusalOf(answer).Code; got != refusal.Name() {
				t.Errorf("%s: refused %s, want %s", what, got, refusal.Name())
			}
		} else if drive.statement != nil && !holdsStatement(statements, drive.statement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's read:\n%s",
				what, drive.statement, len(statements), statementList(statements))
		}
		if drive.alsoStatement != nil && !holdsStatement(statements, drive.alsoStatement) {
			t.Errorf("%s: the window holds no statement matching %s among %d: the tracer did not see the handler's additional read:\n%s",
				what, drive.alsoStatement, len(statements), statementList(statements))
		}
		if drive.provenDaemon {
			if answer.Code != status {
				t.Errorf("%s: answered %d %s, want %d", what, answer.Code, cutBody(answer.Body.String()), status)
			}
			var answered *httptest.ResponseRecorder
			what := writer.who + " on " + target
			statements := w.tracer.window(t, what, 0, func() { answered = w.rig.serve(writer.request(t, target)) })
			requireReadsWrites(t, what, statements)
			for _, query := range []*regexp.Regexp{proofInsert, drive.statement} {
				if !holdsStatement(statements, query) {
					t.Errorf("%s: the window holds no statement matching %s:\n%s", what, query, statementList(statements))
				}
			}
			requireOutsideRosterGrant(t, answered, w.outsideGrant)
			continue
		}
		oracle := writer.request(t, target)
		oracle = oracle.WithContext(context.WithValue(oracle.Context(), writingOracle{}, true))
		answered := w.rig.serve(oracle)
		w.tracer.settle(t, "after "+writer.who+" on "+target)
		if drive.readOnlyRefused {
			if why := notTheGatesRefusal(answer, contracts.DispatchReadOnlyToken, ""); why != "" {
				t.Errorf("%s: %s, want 403 %s", what, why, contracts.DispatchReadOnlyToken)
			}
			if answered.Code != status {
				t.Errorf("%s: writer answered %d %s, want %d", what, answered.Code, cutBody(answered.Body.String()), status)
			}
			continue
		}
		if answer.Code != status {
			t.Errorf("%s: answered %d %s, want %d", what, answer.Code, cutBody(answer.Body.String()), status)
		}
		if refusal := gateRefusalOf(answer).Code; refusal == contracts.DispatchReadOnlyToken || refusal == contracts.DispatchAsOfTokenNotServed {
			t.Errorf("%s: the gate refused a read: %s", what, answer.Body.String())
		}
		if checkAnswer != nil {
			checkAnswer(t, what, answer)
			checkAnswer(t, writer.who+" on "+target, answered)
		}
		if difference := answerDifference(answer, answered, drive.volatile, drive.credential); difference != "" {
			t.Errorf("%s: %s", what, difference)
		}
	}
	if drive.expiredLink {
		w.driveExpiredLink(t, target, drive, status)
	}
}

func (w *driveWorld) driveExpiredLink(t *testing.T, target string, drive rowDrive, status int) {
	t.Helper()
	what := "P at a browser whose linked GitHub account's token has expired, on " + target
	w.tracer.settle(t, "before "+what)
	w.expireLinkedAccount(t)
	request := drivenRequest(newDispatchRequest(t, http.MethodGet, target, nil, drivePerson))
	var answer *httptest.ResponseRecorder
	statements := w.tracer.window(t, what, 0, func() { answer = w.rig.serve(request) })
	requireReadsWrites(t, what, statements)
	for _, want := range []*regexp.Regexp{drive.statement, refreshClaim, refreshedPair} {
		if want != nil && !holdsStatement(statements, want) {
			t.Errorf("%s: the window holds no statement matching %s among %d:\n%s", what, want, len(statements), statementList(statements))
		}
	}
	if answer.Code != status {
		t.Errorf("%s: answered %d %s, want %d", what, answer.Code, cutBody(answer.Body.String()), status)
	}
}

func statementList(statements []drivenStatement) string {
	lines := make([]string, 0, len(statements))
	for _, statement := range statements {
		context := "server"
		if statement.marked {
			context = "request"
		}
		lines = append(lines, "  ["+context+"] "+oneLine(statement.sql))
	}
	return strings.Join(lines, "\n")
}

// TestEveryGETThatWritesMakesItsWrite: every GET row of the table that writes (readWritesState),
// sent with a writing token, the golden machine-login answer with the project scope person and no
// read, makes the write its WriteNote names: the going stream stores the end frame of a run past
// its deadline in going_events. It runs on the drive rig (newDriveRig) with
// only the state those writes read (driveWorld.seedWrites), not the whole seeded store. Each is
// sent in a window as the reads are, which must hold that write, and the store must hold none of
// the row's rows before it and one after.
func TestEveryGETThatWritesMakesItsWrite(t *testing.T) {
	t.Parallel()
	rows, drives := drivenRows(t, readWritesState)
	worlds := map[string]*driveWorld{}
	stored := func(t *testing.T, world *driveWorld, drive rowDrive) int {
		t.Helper()
		var count int
		if err := world.raw.Pool.QueryRow(context.Background(), world.fill(t, drive.stored)).Scan(&count); err != nil {
			t.Fatalf("count what %s stores: %v", drive.stored, err)
		}
		return count
	}
	for _, name := range rows {
		version, _, _ := strings.Cut(strings.TrimPrefix(name, "GET /api/"), "/")
		world := worlds[version]
		if world == nil {
			world = newDriveRig(t)
			world.seedWrites(t)
			world.rig.served.deps.PodView = agentPodDemandReader(t, world)
			worlds[version] = world
		}
		writer := world.brokerSend("the writing token", world.writer)
		t.Run(name, func(t *testing.T) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			if before := stored(t, world, drive); before != 0 {
				t.Fatalf("before the drive the store holds %d of what %s writes, want none", before, name)
			}
			world.tracer.settle(t, "before "+target)
			var answer *httptest.ResponseRecorder
			world.tracer.window(t, target, 0, func() { answer = world.rig.serve(writer.request(t, target)) })
			if answer.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", target, answer.Code, cutBody(answer.Body.String()))
			}
			if after := stored(t, world, drive); after != 1 {
				t.Errorf("GET %s: the store holds %d of what it writes (%s), want one", target, after, drive.stored)
			}
		})
	}
}
