package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The routes module v1legacy holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("v1legacy",
	"DELETE /api/v1/artifacts/{id}",
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}",
	"DELETE /api/v1/asks/{id}/followers/{session_id}",
	"DELETE /api/v1/comments/{id}",
	"DELETE /api/v1/comments/{id}/followers/{session_id}",
	"DELETE /api/v1/delivery/session-groups/{id}",
	"DELETE /api/v1/issues/{key}/claim",
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}",
	"DELETE /api/v1/me/agent-tokens/{id}",
	"DELETE /api/v1/me/asks/{id}/snooze",
	"DELETE /api/v1/messages/{id}",
	"DELETE /api/v1/priorities/{id}",
	"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	"DELETE /api/v1/projects/{key}/proven-sessions",
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	"GET /api/v1",
	"GET /api/v1/agents",
	"GET /api/v1/agents/known",
	"GET /api/v1/agents/{session_id}/answers",
	"GET /api/v1/agents/{session_id}/artifacts",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/agents/{session_id}/messages",
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/artifacts/{id}/asks",
	"GET /api/v1/artifacts/{id}/blocks",
	"GET /api/v1/artifacts/{id}/blocks/{block_id}",
	"GET /api/v1/artifacts/{id}/changes",
	"GET /api/v1/artifacts/{id}/comments",
	"GET /api/v1/artifacts/{id}/events",
	"GET /api/v1/artifacts/{id}/references",
	"GET /api/v1/artifacts/{id}/reviews",
	"GET /api/v1/artifacts/{id}/spec-form",
	"GET /api/v1/artifacts/{id}/subscribers",
	"GET /api/v1/artifacts/{id}/text",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/asks/open",
	"GET /api/v1/asks/{id}",
	"GET /api/v1/asks/{id}/followers",
	"GET /api/v1/block-links",
	"GET /api/v1/broadcasts",
	"GET /api/v1/broadcasts/{id}",
	"GET /api/v1/ci-reconcile/passes",
	"GET /api/v1/comments/{id}",
	"GET /api/v1/comments/{id}/blocks",
	"GET /api/v1/comments/{id}/history",
	"GET /api/v1/credential-grants",
	"GET /api/v1/credential-requests",
	"GET /api/v1/credentials/capabilities",
	"GET /api/v1/dashboard/builds",
	"GET /api/v1/delivery/runs/{id}",
	"GET /api/v1/deploys",
	"GET /api/v1/events/log",
	"GET /api/v1/github/app-installation/{owner}/{repo}",
	"GET /api/v1/going/capability",
	"GET /api/v1/going/catalogue",
	"GET /api/v1/going/requests/{id}/stream",
	"GET /api/v1/handoffs/{id}",
	"GET /api/v1/inbox",
	"GET /api/v1/issues",
	"GET /api/v1/issues/resolve",
	"GET /api/v1/issues/{key}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/issues/{key}/asks",
	"GET /api/v1/issues/{key}/collaborators",
	"GET /api/v1/issues/{key}/comments",
	"GET /api/v1/issues/{key}/constraints",
	"GET /api/v1/issues/{key}/coverage",
	"GET /api/v1/issues/{key}/decisions",
	"GET /api/v1/issues/{key}/events",
	"GET /api/v1/issues/{key}/handoffs",
	"GET /api/v1/issues/{key}/handoffs/bodies",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest",
	"GET /api/v1/issues/{key}/legion",
	"GET /api/v1/issues/{key}/messages",
	"GET /api/v1/issues/{key}/messages/{id}",
	"GET /api/v1/issues/{key}/proposed",
	"GET /api/v1/issues/{key}/references",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v1/issues/{key}/role-holders",
	"GET /api/v1/issues/{key}/steps",
	"GET /api/v1/issues/{key}/subscribers",
	"GET /api/v1/issues/{key}/summary",
	"GET /api/v1/lenses",
	"GET /api/v1/limits",
	"GET /api/v1/machine-logins",
	"GET /api/v1/me/agent-tokens",
	"GET /api/v1/me/agents/state",
	"GET /api/v1/me/agreements",
	"GET /api/v1/me/answers",
	"GET /api/v1/me/documents/{id}/read",
	"GET /api/v1/me/replies",
	"GET /api/v1/me/reviews",
	"GET /api/v1/me/state",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail",
	"GET /api/v1/messages/{id}",
	"GET /api/v1/messages/{id}/blocks",
	"GET /api/v1/messages/{id}/history",
	"GET /api/v1/near-copy-checks",
	"GET /api/v1/near-copy-checks/{id}",
	"GET /api/v1/people",
	"GET /api/v1/people/{login}/nodes",
	"GET /api/v1/priorities",
	"GET /api/v1/priorities/{id}/history",
	"GET /api/v1/projects",
	"GET /api/v1/projects/{key}/architecture",
	"GET /api/v1/projects/{key}/architecture-source",
	"GET /api/v1/projects/{key}/architecture-sources",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts/{slug}",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/projects/{key}/plans",
	"GET /api/v1/projects/{key}/related",
	"GET /api/v1/projects/{key}/results",
	"GET /api/v1/projects/{key}/spec-sources",
	"GET /api/v1/reference-targets",
	"GET /api/v1/references",
	"GET /api/v1/references/questions",
	"GET /api/v1/related-checks",
	"GET /api/v1/schema/blocks",
	"GET /api/v1/search",
	"GET /api/v1/search/coverage",
	"GET /api/v1/search/results",
	"GET /api/v1/settings/architecture-sources",
	"GET /api/v1/settings/new-issue",
	"GET /api/v1/settings/project-default-assignees",
	"GET /api/v1/signins",
	"GET /api/v1/users",
	"GET /api/v1/whoami",
	"PATCH /api/v1/artifacts/{id}",
	"PATCH /api/v1/asks/{id}",
	"PATCH /api/v1/comments/{id}",
	"PATCH /api/v1/delivery/session-groups/{id}",
	"PATCH /api/v1/issues/{key}",
	"PATCH /api/v1/me/agent-tokens/{id}",
	"PATCH /api/v1/messages/{id}",
	"PATCH /api/v1/priorities/{id}",
	"POST /api/v1/agents/{session_id}/artifacts",
	"POST /api/v1/agents/{session_id}/messages",
	"POST /api/v1/artifacts/{id}/approval-requests",
	"POST /api/v1/artifacts/{id}/asks",
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
	"POST /api/v1/artifacts/{id}/comments",
	"POST /api/v1/artifacts/{id}/edits",
	"POST /api/v1/artifacts/{id}/plan-reviews",
	"POST /api/v1/artifacts/{id}/rebuild",
	"POST /api/v1/artifacts/{id}/reviews",
	"POST /api/v1/artifacts/{id}/versions",
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/decline",
	"POST /api/v1/asks/{id}/resolve",
	"POST /api/v1/broadcasts",
	"POST /api/v1/comments/{id}/accept",
	"POST /api/v1/comments/{id}/deliveries",
	"POST /api/v1/comments/{id}/reject",
	"POST /api/v1/comments/{id}/reopen",
	"POST /api/v1/comments/{id}/reply",
	"POST /api/v1/comments/{id}/resolve",
	"POST /api/v1/credential-grants/{id}/revoke",
	"POST /api/v1/credential-requests/machine-lookup",
	"POST /api/v1/credential-requests/{id}/approve",
	"POST /api/v1/credential-requests/{id}/deny",
	"POST /api/v1/credential-requests/{id}/dismiss",
	"POST /api/v1/delivery/session-groups",
	"POST /api/v1/deploys",
	"POST /api/v1/going/requests",
	"POST /api/v1/issues",
	"POST /api/v1/issues/{key}/artifacts",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits",
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions",
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v1/issues/{key}/claim",
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v1/issues/{key}/constraints",
	"POST /api/v1/issues/{key}/handoffs/{phase}",
	"POST /api/v1/issues/{key}/lenses",
	"POST /api/v1/issues/{key}/messages",
	"POST /api/v1/issues/{key}/nodes/{id}/findings",
	"POST /api/v1/issues/{key}/nodes/{id}/pointers",
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	"POST /api/v1/issues/{key}/results",
	"POST /api/v1/issues/{key}/results/dry-run",
	"POST /api/v1/issues/{key}/risks",
	"POST /api/v1/issues/{key}/status-change",
	"POST /api/v1/machine-logins/{id}/revoke",
	"POST /api/v1/markdown/file-round-trip",
	"POST /api/v1/markdown/round-trip",
	"POST /api/v1/me/agent-tokens",
	"POST /api/v1/me/inbox/dismiss",
	"POST /api/v1/me/inbox/dismiss-by-type",
	"POST /api/v1/me/inbox/read",
	"POST /api/v1/me/inbox/read-by-type",
	"POST /api/v1/messages/{id}/deliveries",
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
	"POST /api/v1/messages/{id}/reply",
	"POST /api/v1/priorities",
	"POST /api/v1/projects",
	"POST /api/v1/projects/{key}/architecture-source/sync",
	"POST /api/v1/projects/{key}/architecture-sources/sync",
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	"POST /api/v1/projects/{key}/artifacts",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits",
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v1/projects/{key}/results",
	"POST /api/v1/results/{id}/retract",
	"POST /api/v1/signins/{id}/revoke",
	"PUT /api/v1/asks/{id}/agreement",
	"PUT /api/v1/asks/{id}/asked-of",
	"PUT /api/v1/asks/{id}/followers/{session_id}",
	"PUT /api/v1/comments/{id}/followers/{session_id}",
	"PUT /api/v1/issues/{key}/design-gates",
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v1/issues/{key}/role-holders",
	"PUT /api/v1/issues/{key}/steps/{id}",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
	"PUT /api/v1/me/agents/{session_id}/state",
	"PUT /api/v1/me/asks/{id}/snooze",
	"PUT /api/v1/me/documents/{id}/read",
	"PUT /api/v1/me/issues/{key}/state",
	"PUT /api/v1/me/threads/{id}/read",
	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	"PUT /api/v1/projects/{key}/default-assignee",
	"PUT /api/v1/projects/{key}/default-repository",
	"PUT /api/v1/projects/{key}/gated-steps",
	"PUT /api/v1/projects/{key}/proven-sessions",
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1":               {target: "/api/v1", fromMemory: "the route index is built in memory when the table is registered"},
	"GET /api/v1/schema/blocks": {target: "/api/v1/schema/blocks", fromMemory: "the block schema is a constant of the document package"},
	"GET /api/v1/limits":        {target: "/api/v1/limits", fromMemory: "the limits are constants"},
	"GET /api/v1/deploys":       {target: "/api/v1/deploys?repo=acme/widgets", statement: statementOf(`\bfrom\s+deploys\b`)},
	"GET /api/v1/projects":      {target: "/api/v1/projects", statement: statementOf(`\bcoalesce\(open_asks\.total\b`)},
	"GET /api/v1/projects/{key}/artifacts": {target: "/api/v1/projects/$project/artifacts",
		statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+project_key\s*=\s*\$1\s+and\s+not\s+is_primary\b`)},
	"GET /api/v1/projects/{key}/related": {
		target:    "/api/v1/projects/$relatedProject/related?title=Drive+every+row&text=The+issue+page+lists+every+open+ask",
		statement: statementOf(`\btext_lexemes\s+as\s*\(`),
	},
	// The handler asks GitHub; its one statement is the GitHub client's read of the rate limit
	// GitHub last answered, which it reads before it asks.
	"GET /api/v1/github/app-installation/{owner}/{repo}": {target: "/api/v1/github/app-installation/acme/widgets",
		statement: statementOf(`\bfrom\s+github_rate_limits\s+where\s+scope\b`)},
	"GET /api/v1/settings/architecture-sources":       {target: "/api/v1/settings/architecture-sources", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-sources": {target: "/api/v1/projects/$project/architecture-sources", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture-source":  {target: "/api/v1/projects/$project/architecture-source", statement: statementOf(`\bfrom\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/architecture": {target: "/api/v1/projects/$project/architecture",
		statement: statementOf(`\bfrom\s+components\s+c\s+join\s+architecture_sources\b`)},
	"GET /api/v1/projects/{key}/spec-sources": {target: "/api/v1/projects/$project/spec-sources",
		statement: statementOf(`\bfrom\s+spec_sources\s+where\s+project_key\s*=\s*\$1\s+order\s+by\s+repo\b`)},
	// A project's spec check results at one commit, which a CI run's results token or Dispatch's
	// read of a CI-results run writes.
	"GET /api/v1/projects/{key}/results": {target: "/api/v1/projects/$project/results?commit=0123456789abcdef0123456789abcdef01234567",
		statement: statementOf(`\bfrom\s+spec_check_results\s+where\s+project_key\b`)},
	"GET /api/v1/projects/{key}/plans": {target: "/api/v1/projects/$project/plans",
		statement: statementOf(`\bwith\s+finished\s+as\b`)},
	"GET /api/v1/settings/project-default-assignees": {target: "/api/v1/settings/project-default-assignees",
		statement: statementOf(`\bselect\s+key,\s*default_assignee\s+from\s+projects\b`)},
	"GET /api/v1/settings/new-issue": {target: "/api/v1/settings/new-issue", fromMemory: "the new-issue settings are the deployment's configuration, held in memory"},
	"GET /api/v1/delivery/runs/{id}": {target: "/api/v1/delivery/runs/$pipelineRun",
		statement: statementOf(`\bfrom\s+delivery_run_jobs\s+where\s+repo\s*=\s*\$1\s+and\s+run_id\s*=\s*\$2\b`)},
	// The plan of the merge window's repository at its cap, from the queue the seed recorded.
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail": {target: "/api/v1/merge-window/repos/" + driveWindowRepo + "/tail",
		statement: statementOf(`\bfrom\s+merge_window_queues\s+where\s+repo\s*=\s*\$1\b`),
		volatile:  []volatileMember{{"made_at", readTime}}},
	"GET /api/v1/ci-reconcile/passes": {target: "/api/v1/ci-reconcile/passes", statement: statementOf(`\bci_reconcile_passes\b`)},
	"GET /api/v1/me/agent-tokens":     {target: "/api/v1/me/agent-tokens", statement: statementOf(`\bfrom\s+agent_read_tokens\s+where\s+owner\s*=\s*\$1\b`)},
	"GET /api/v1/users":               {target: "/api/v1/users", statement: statementOf(`\bselect\s+email\s+from\s+people\s+order\s+by\s+email\b`)},
	"GET /api/v1/people":              {target: "/api/v1/people", statement: statementOf(`\bselect\s+name,\s*email\s+from\s+people\s+order\s+by\s+email\b`)},
	// P's page lists P's reply (the seed's comments), so the route runs its list, the statement
	// that runs only once the page is shown. Every credential of the drive acts as P, so a page
	// shown to nobody would answer P, its own reader, an empty 200, which the list's absence alone
	// tells apart.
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
	"GET /api/v1/issues":                  {target: "/api/v1/issues?project=$project", statement: statementOf(`\bwith\s+recursive\s+advances_relations\s+as\b`)},
	"GET /api/v1/issues/resolve":          {target: "/api/v1/issues/resolve?ref=$issue", statement: statementOf(`\bselect\s+key\s+from\s+issues\s+where\s+key\s*=\s*\$1\b`)},
	"GET /api/v1/issues/{key}":            {target: "/api/v1/issues/$issue", statement: statementOf(`\bfrom\s+design_gates\s+where\s+issue\b`)},
	"GET /api/v1/issues/{key}/summary":    {target: "/api/v1/issues/$issue/summary", statement: statementOf(`\bselect\s+key,\s*project_key,\s*title,\s*status\s+from\s+issues\b`)},
	"GET /api/v1/issues/{key}/events":     {target: "/api/v1/issues/$issue/events", statement: statementOf(`\bselect\s+last_seq,\s*created_at\s+from\s+issues\b`)},
	// refs.Closure tags each statement it runs (refs.ClosureTag), its one-hop reads in each direction.
	"GET /api/v1/issues/{key}/references": {target: "/api/v1/issues/$issue/references", statement: statementOf(regexp.QuoteMeta(refs.ClosureTag))},
	"GET /api/v1/issues/{key}/collaborators": {target: "/api/v1/issues/$issue/collaborators",
		statement: statementOf(`\bselect\s+assignee\s+from\s+issues\s+where\s+key\b`)},
	"GET /api/v1/references": {target: "/api/v1/references?to=$issueRef&since=0", statement: statementOf(`\bfrom\s+graph_edges\s+g\b`)},
	// refs.questionMap's one statement, which starts from the document's id as a one-row values list.
	"GET /api/v1/references/questions": {target: "/api/v1/references/questions?kind=artifact&id=$spec", statement: statementOf(`\bfrom\s+\(values\s+\(\$1::uuid\)\)\s+d\s+\(id\)`)},
	"GET /api/v1/reference-targets":    {target: "/api/v1/reference-targets?ref=$issueRef&ref=$specRef", statement: statementOf(`\ba\.ref_key,\s*a\.issue_key\b`)},
	"GET /api/v1/block-links":          {target: "/api/v1/block-links?from=$linksRef&to=$specRef", statement: statementOf(`\bblock_refs\b`)},
	"GET /api/v1/lenses":               {target: "/api/v1/lenses?on=$issueRef", statement: statementOf(`\bt\.to_kind\s*=\s*\$1\s+and\s+t\.to_id\s*=\s*\$2\s+and\s+t\.kind\s*=\s*'part_of'\s+and\s+t\.from_kind\s*=\s*'lens'`)},
	// The read of the issue's project, which the list is held to before the listener is asked.
	"GET /api/v1/issues/{key}/subscribers": {target: "/api/v1/issues/$issue/subscribers",
		statement: statementOf(`\bselect\s+i\.project_key,\s*p\.visibility\s*=\s*'private'\s+from\s+(public\.)?issues\s+i\s+join\s+(public\.)?projects\b`)},
	"GET /api/v1/issues/{key}/artifacts": {target: "/api/v1/issues/$issue/artifacts", statement: statementOf(`\bfrom\s+artifacts\s+left\s+join\s+artifact_deletions\s+on\s+artifact_deletions\.artifact_id\s*=\s*artifacts\.id\s+where\s+issue_key\s*=\s*\$1\s+and\s+artifact_deletions\.deleted_at\s+is\s+null\s+and\s+not\s+exists\s*\(\s*select\s+1\s+from\s+artifact_retirements\b`)},
	// The after_merge and default_branch checks' read of whether a commit is on their branch.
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
	"GET /api/v1/me/answers":    {target: "/api/v1/me/answers", statement: statementOf(`\bwith\s+answered\s+as\b`)},
	"GET /api/v1/me/agreements": {target: "/api/v1/me/agreements", statement: statementOf(`\bfrom\s+answer_agreements\s+g\b`)},
	"GET /api/v1/me/reviews":    {target: "/api/v1/me/reviews", statement: statementOf(`\bfrom\s+artifact_reviews\s+review\b`)},
	"GET /api/v1/me/replies": {target: "/api/v1/me/replies?state=inbox", statement: statementOf(`\bfrom\s+user_threads\s+u\b`),
		alsoStatement: gateVersionProbe,
		volatile:      []volatileMember{{"as_of", readTime}}},
	"GET /api/v1/search": {target: "/api/v1/search?q=drive", statement: searchEngineReadingStatement,
		volatile: []volatileMember{{"took_ms", searchTook}, {"search_id", searchRecorded}}},
	"GET /api/v1/search/results": {target: "/api/v1/search/results?q=drive", statement: searchEngineReadingStatement,
		volatile: []volatileMember{{"took_ms", searchTook}, {"search_id", searchRecorded}}},
	"GET /api/v1/search/coverage": {target: "/api/v1/search/coverage", statement: statementOf(`\bwith\s+deltas\s+as\b`),
		volatile: []volatileMember{
			{"kinds.*.oldest_lacking_seconds", "how long the oldest item lacking a vector has waited, counted to the moment of the read"},
			{"total.oldest_lacking_seconds", "the same wait, over every kind"},
		}},
	"GET " + goingCataloguePath:                        {target: goingCataloguePath, fromMemory: "the catalogue is built from the table when it is registered"},
	"GET /api/v1/related-checks":                       {target: "/api/v1/related-checks", statement: statementOf(`\bfrom\s+related_checks\b`)},
	"GET /api/v1/near-copy-checks":                     {target: "/api/v1/near-copy-checks?project=$project", statement: statementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/near-copy-checks/{id}":                {target: "/api/v1/near-copy-checks/$nearCopy", statement: statementOf(`\bfrom\s+near_copy_checks\b`)},
	"GET /api/v1/going/capability":                     {target: "/api/v1/going/capability", fromMemory: "it answers whether the deployment configured a model"},
	"GET /api/v1/agents":                               {target: "/api/v1/agents", statement: statementOf(`\ba\.author->>'kind'\s*=\s*'session'`)},
	"GET /api/v1/agents/known":                         {target: "/api/v1/agents/known?id=$session", statement: statementOf(`\bfrom\s+unnest\(\$1::text\[\]\)\s+with\s+ordinality\s+as\s+asked\b`)},
	"GET /api/v1/agents/{session_id}/answers":          {target: "/api/v1/agents/$session/answers?since=$answersSince", statement: statementOf(`\bwith\s+reached_by_destination\s+as\b`)},
	"GET /api/v1/agents/{session_id}/messages":         {target: "/api/v1/agents/$session/messages", statement: statementOf(`\bwith\s+recursive\s+direct_roots\s+as\b`)},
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
	"GET /api/v1/asks/{id}":             {target: "/api/v1/asks/$ask", statement: statementOf(`\bfrom\s+ask_followers\s+where\s+ask_id\s*=\s*\$1\b`)},
	"GET /api/v1/asks/{id}/followers":   {target: "/api/v1/asks/$followedAsk/followers", statement: statementOf(`^\s*select\s+a\.issue_key,\s*a\.artifact_id::text\s+from\s+asks\s+a\s+where\s+a\.id\s*=\s*\$1\s*$`)},
	"GET /api/v1/issues/{key}/comments": {target: "/api/v1/issues/$issue/comments", statement: statementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v1/comments/{id}":         {target: "/api/v1/comments/$comment", statement: statementOf(`\bfrom\s+comment_mentions\s+where\s+comment_id\b`)},
	"GET /api/v1/comments/{id}/blocks":  {target: "/api/v1/comments/$comment/blocks", statement: statementOf(`\bleft\s+join\s+comment_block_state\b`)},
	"GET /api/v1/comments/{id}/history": {target: "/api/v1/comments/$correctedComment/history", statement: statementOf(postHistoryStatement)},
	// A document's own asks, comments and events are an unlinked project document's: the
	// guide (an issue's document answers ARTIFACT_LINKED, naming its issue's routes).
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
	// versions.Texts, the one read of both versions the change set compares.
	"GET /api/v1/artifacts/{id}/changes": {target: "/api/v1/artifacts/$notes/changes?from=1&to=2",
		statement: accessorVersionRead(`v\.renderer_version`, `any\(\$2::int\[\]\)`)},
	// versions.Text, the read of the version the spec form is shown of.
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
})

var _ = AddGetWriteDrives(map[string]rowDrive{
	"GET /api/v1/going/requests/{id}/stream": {
		target:    "/api/v1/going/requests/$going/stream",
		statement: statementOf(`\binsert\s+into\s+going_events\b`),
		stored:    "select count(*) from going_events where request_id = '$going'::uuid",
	},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/issues":                       {succeeds: true, body: map[string]any{"project": "LOCK", "title": "Every create stores its node", "spec": "A spec.\n"}},
	"POST /api/v1/issues/{key}/artifacts":       {succeeds: true, body: map[string]any{"name": "notes.md", "content": "# Notes\n"}},
	"POST /api/v1/projects/{key}/artifacts":     {succeeds: true, body: map[string]any{"name": "Playbook.md", "content": "# Playbook\n"}},
	"POST /api/v1/issues/{key}/asks":            {succeeds: true, body: map[string]any{"question": "Does the issue's ask name its project?"}},
	"POST /api/v1/artifacts/{id}/asks":          {succeeds: true, body: map[string]any{"question": "Does the document's ask name its project?"}},
	"POST /api/v1/issues/{key}/comments":        {succeeds: true, body: map[string]any{"body": "A remark on the issue."}},
	"POST /api/v1/issues/{key}/status-change":   {succeeds: true, body: map[string]any{"status": "in_progress", "include_children": true}},
	"POST /api/v1/artifacts/{id}/comments":      {succeeds: true, body: map[string]any{"body": "A remark on the document."}},
	"POST /api/v1/issues/{key}/messages":        {succeeds: true, body: map[string]any{"body": "A message on the issue."}},
	"POST /api/v1/agents/{session_id}/messages": {succeeds: true, body: map[string]any{"body": "Another direct message.", "delivery": "btw"}},
	"POST /api/v1/broadcasts":                   {succeeds: true, body: map[string]any{"body": "To everyone.", "delivery": "btw", "session_ids": []string{"s1"}}},
	"POST /api/v1/comments/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it ships."}},
	"POST /api/v1/messages/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "All green."}},
	"POST /api/v1/artifacts/{id}/approval-requests": {succeeds: true, session: true, body: map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}},
	"POST /api/v1/agents/{session_id}/artifacts":    {succeeds: true, upload: true},

	"POST /api/v1/artifacts/{id}/edits":                  askBlockEdit("every-create-document-edit", "Does an edited document's ask name its project?"),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":   askBlockEdit("every-create-spec-edit", "Does an edited spec's ask name its project?"),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits": askBlockEdit("every-create-slug-edit", "Does an ask edited in by slug name its project?"),
	"POST /api/v1/comments/{id}/accept":                  {succeeds: true, askBlock: acceptedAskBlock},
	"POST /api/v1/artifacts/{id}/rebuild": {succeeds: true, askBlock: rebuiltAskBlock, body: map[string]any{
		"markdown": "# Unloadable\n\n" + askBlockMarkdown(rebuiltAskBlock, "Does a rebuilt document's ask name its project?")}},
	"POST /api/v1/artifacts/{id}/versions":                  {succeeds: true, body: map[string]any{"summary": "The project document, named."}},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   {succeeds: true, body: map[string]any{"summary": "The spec, named."}},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": {succeeds: true, body: map[string]any{"summary": "The project document, named by its slug."}},

	"POST /api/v1/issues/{key}/claim":            noObject,
	"POST /api/v1/issues/{key}/results":          noObject,
	"POST /api/v1/issues/{key}/results/dry-run":  noObject,
	"POST /api/v1/issues/{key}/handoffs/{phase}": noObject,
	"POST /api/v1/results/{id}/retract":          noObject,
	// The reasoning nodes, a node's state and the pre-mortem conversion:
	// each writes nodes and tuples of the store alone and no row of a project-owned table, and the
	// fixture's paths name no node of the issue under {id} and no pre-mortem under {slug}, so each
	// is called with the empty body and refused.
	"POST /api/v1/issues/{key}/lenses":                                     noObject,
	"POST /api/v1/issues/{key}/risks":                                      noObject,
	"POST /api/v1/issues/{key}/constraints":                                noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/state":                           noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":                          noObject,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":         noObject,
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": noObject,
	"POST /api/v1/projects/{key}/architecture-sources/sync":                noObject,
	"POST /api/v1/projects/{key}/architecture-source/sync":                 noObject,
	"POST /api/v1/projects/{key}/related":                                  noObject,
	"POST /api/v1/projects/{key}/results":                                  noObject,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":                   noObject,
	"POST /api/v1/artifacts/{id}/reviews":                                  noObject,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":                noObject,
	"POST /api/v1/artifacts/{id}/plan-reviews":                             noObject,
	"POST /api/v1/asks/{id}/answer":                                        noObject,
	"POST /api/v1/asks/{id}/resolve":                                       noObject,
	"POST /api/v1/asks/{id}/decline":                                       noObject,
	"POST /api/v1/comments/{id}/resolve":                                   noObject,
	"POST /api/v1/comments/{id}/reopen":                                    noObject,
	"POST /api/v1/comments/{id}/deliveries":                                noObject,
	"POST /api/v1/comments/{id}/reject":                                    noObject,
	"POST /api/v1/messages/{id}/deliveries":                                noObject,
	"POST /api/v1/going/requests":                                          noObject,
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":               noObject,
	"POST /api/v1/me/agent-tokens":                                         noObject,
	"POST /api/v1/me/inbox/read":                                           noObject,
	"POST /api/v1/me/inbox/read-by-type":                                   noObject,
	"POST /api/v1/me/inbox/dismiss":                                        noObject,
	"POST /api/v1/me/inbox/dismiss-by-type":                                noObject,
	"POST /api/v1/projects":                                                noObject,
	"POST /api/v1/priorities":                                              noObject,
	"POST /api/v1/deploys":                                                 noObject,
	"POST /api/v1/delivery/session-groups":                                 noObject,
	"POST /api/v1/credential-requests/{id}/approve":                        noObject,
	"POST /api/v1/credential-requests/{id}/deny":                           noObject,
	"POST /api/v1/credential-requests/{id}/dismiss":                        noObject,
	"POST /api/v1/credential-requests/machine-lookup":                      noObject,
	"POST /api/v1/credential-grants/{id}/revoke":                           noObject,
	"POST /api/v1/machine-logins/{id}/revoke":                              noObject,
	"POST /api/v1/signins/{id}/revoke":                                     noObject,
	"POST /api/v1/markdown/round-trip":                                     noObject,
	"POST /api/v1/markdown/file-round-trip":                                noObject,
})

var _ = AddGoingMutatingRoutesWithNoTool([]string{
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}",
	"DELETE /api/v1/delivery/session-groups/{id}",
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}",
	"DELETE /api/v1/me/agent-tokens/{id}",
	"DELETE /api/v1/me/asks/{id}/snooze",
	"DELETE /api/v1/priorities/{id}",
	// The architecture sources setting's two writes, which dispatch_architecture_source performs.
	// goingToolRoutes gives neither a row on purpose: each names which repositories' architecture
	// model a project holds, and the loop that proposes operations on Dispatch's graph must never
	// propose that. Keep both here; never give either a row.
	"DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	// The proven-sessions setting's two routes, which dispatch_project_update performs.
	// goingToolRoutes gives neither a row on purpose: each turns a check of a project on or off,
	// and the loop that proposes operations on Dispatch's graph must never propose that. Keep
	// both here; never give either a row.
	"DELETE /api/v1/projects/{key}/proven-sessions",
	// The spec sources setting's two writes, which dispatch_spec_source performs. goingToolRoutes
	// gives neither a row on purpose: each names which repositories' approved spec a project
	// holds, and the loop that proposes operations on Dispatch's graph must never propose that.
	// Keep both here; never give either a row.
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
	// dispatch_artifact_rename's rename. goingToolRoutes gives it no row on purpose, for the reason
	// goingToolsLeftOut gives. Keep it here; never give it a row.
	"PATCH /api/v1/artifacts/{id}",
	"PATCH /api/v1/delivery/session-groups/{id}",
	"PATCH /api/v1/me/agent-tokens/{id}",
	"PATCH /api/v1/priorities/{id}",
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
	"POST /api/v1/artifacts/{id}/rebuild",
	// The two review routes: this one, the document header's, and the one dispatch_review
	// performs (below). goingToolRoutes gives neither a row on purpose: a review records an
	// approval or a changes request in a person's name, and the loop that proposes operations on
	// Dispatch's graph must never propose one. Keep both here; never give either a row.
	"POST /api/v1/artifacts/{id}/reviews",
	"POST /api/v1/artifacts/{id}/versions",
	// dispatch_review's review, kept here for the reason the document header's above is.
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
	// dispatch_answer's answer, kept here for the reason the reviews above are: an answer records
	// a person's answer in their name, and an approval request's answer is a review of its
	// document. goingToolRoutes gives it no row on purpose; never give it one.
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/decline",
	"POST /api/v1/broadcasts",
	// dispatch_accept_suggestion's accept, kept here for the reason the rename above is.
	"POST /api/v1/comments/{id}/accept",
	"POST /api/v1/comments/{id}/deliveries",
	// dispatch_reject_suggestion's reject, kept here for the reason the rename above is.
	"POST /api/v1/comments/{id}/reject",
	// dispatch_reopen_comment's reopen, kept here for the reason the rename above is.
	"POST /api/v1/comments/{id}/reopen",
	"POST /api/v1/comments/{id}/reply",
	"POST /api/v1/credential-grants/{id}/revoke",
	"POST /api/v1/credential-requests/machine-lookup",
	"POST /api/v1/credential-requests/{id}/approve",
	"POST /api/v1/credential-requests/{id}/deny",
	"POST /api/v1/credential-requests/{id}/dismiss",
	"POST /api/v1/delivery/session-groups",
	"POST /api/v1/going/requests",
	// The pre-mortem conversion dispatch_premortem_convert performs: it retires a document once,
	// turning it into a lens and its risks (spec requirement r-premortem-nodes), so the
	// loop that proposes operations on the graph must never propose it, and goingToolRoutes gives
	// it no row for that reason, as it gives dispatch_review's routes none. Keep it here; never
	// give it a row.
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions",
	// The settle dispatch_settle performs: a settle written by a person's credential records that
	// the person settled a proposal, which is the person's own call
	// (spec requirement r-proposed), so goingToolRoutes gives it no row for the reason
	// it gives the review routes none. Keep it here; never give it a row.
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	// The write of a node's state dispatch_state performs: it moves a node out of settled, undoing
	// a settle, and into gone, which is final, and a person's credential passes the settle's caller
	// rule for both (spec requirement r-proposed), so goingToolRoutes gives it no row for
	// the reason it gives the settle none. Keep it here; never give it a row.
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	// A result's dry run, which writes nothing: dispatch_result's record row is the write.
	"POST /api/v1/issues/{key}/results/dry-run",
	"POST /api/v1/machine-logins/{id}/revoke",
	"POST /api/v1/markdown/file-round-trip",
	"POST /api/v1/markdown/round-trip",
	"POST /api/v1/me/agent-tokens",
	"POST /api/v1/me/inbox/dismiss",
	"POST /api/v1/me/inbox/dismiss-by-type",
	"POST /api/v1/me/inbox/read",
	"POST /api/v1/me/inbox/read-by-type",
	"POST /api/v1/messages/{id}/deliveries",
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
	"POST /api/v1/priorities",
	"POST /api/v1/projects/{key}/architecture-source/sync",
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions",
	"POST /api/v1/projects/{key}/related",
	// Only a CI job's results token writes this row, and the going loop acts as an agent session,
	// so no tool of the catalogue performs it.
	"POST /api/v1/projects/{key}/results",
	"POST /api/v1/signins/{id}/revoke",
	// A person's agree mark, kept here for the reason the answer above is: a mark is the person's
	// own word that an answer given for them was right, which no proposed operation may give.
	"PUT /api/v1/asks/{id}/agreement",
	"PUT /api/v1/asks/{id}/asked-of",
	"PUT /api/v1/issues/{key}/design-gates",
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v1/issues/{key}/role-holders",
	"PUT /api/v1/issues/{key}/steps/{id}",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
	"PUT /api/v1/me/agents/{session_id}/state",
	"PUT /api/v1/me/asks/{id}/snooze",
	"PUT /api/v1/me/documents/{id}/read",
	"PUT /api/v1/me/issues/{key}/state",
	"PUT /api/v1/me/threads/{id}/read",
	// The architecture sources setting's other write, kept here for the reason its DELETE above is.
	"PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}",
	"PUT /api/v1/projects/{key}/default-assignee",
	"PUT /api/v1/projects/{key}/default-repository",
	"PUT /api/v1/projects/{key}/gated-steps",
	// The proven-sessions setting's other route, kept here for the reason its DELETE above is.
	"PUT /api/v1/projects/{key}/proven-sessions",
	// The spec sources setting's other write, kept here for the reason its DELETE above is.
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}",
})

var _ = AddAsOfEqualityRows([]asOfRow{
	{route: "GET /api/v1/issues/{key}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent })},
	{route: "GET /api/v1/issues", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/issues?project=" + asOfProject })},
	{route: "GET /api/v1/issues/resolve", reads: asOfOne(func(*asOfWorld) string {
		return "/api/v1/issues/resolve?" + url.Values{"ref": {asOfExternalRef}}.Encode()
	})},
	{route: "GET /api/v1/issues/{key}/events", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/events" })},
	{route: "GET /api/v1/artifacts/{id}/events", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/events" })},
	{route: "GET /api/v1/events/log", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/events/log?after=0" })},
	{route: "GET /api/v1/issues/{key}/comments", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/comments" })},
	{route: "GET /api/v1/artifacts/{id}/comments", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/comments" })},
	{route: "GET /api/v1/comments/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/comments/" + w.threadRoot })},
	{route: "GET /api/v1/issues/{key}/messages", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/messages" })},
	{route: "GET /api/v1/comments/{id}/history", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/comments/" + w.threadRoot + "/history" })},
	{route: "GET /api/v1/messages/{id}/history", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/messages/" + w.editedMessage + "/history" })},
	{route: "GET /api/v1/issues/{key}/messages/{id}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/messages/" + w.editedMessage
	})},
	{route: "GET /api/v1/messages/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/messages/" + w.delivered })},
	{route: "GET /api/v1/issues/{key}/asks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/asks?state=all&thread=1"
	})},
	{route: "GET /api/v1/artifacts/{id}/asks", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/asks?state=all" })},
	{route: "GET /api/v1/asks/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/asks/" + w.approval })},
	{route: "GET /api/v1/issues/{key}/artifacts", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/artifacts" })},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/artifacts/" + w.notesSlug
	})},
	{route: "GET /api/v1/projects/{key}/artifacts", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/projects/" + asOfProject + "/artifacts" })},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/projects/" + asOfProject + "/artifacts/" + w.handbookSlug
	})},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/agents/" + asOfAgentSession + "/artifacts/" + w.uploadSlug
	})},
	{route: "GET /api/v1/artifacts/{id}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{{target: "/api/v1/artifacts/" + w.notes}, {target: "/api/v1/artifacts/" + w.removed, removed: true}}
	}},
	{route: "GET /api/v1/artifacts/{id}/text", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.spec + "/text?blocks=true" })},
	{route: "GET /api/v1/artifacts/{id}/versions/{number}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{{target: "/api/v1/artifacts/" + w.notes + "/versions/2"}, {target: "/api/v1/artifacts/" + w.notes + "/versions/3", missing: true}}
	}},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/artifacts/" + w.notesSlug + "/blocks"
	})},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/projects/" + asOfProject + "/artifacts/" + w.handbookSlug + "/blocks"
	})},
	{route: "GET /api/v1/issues/{key}/results", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/results" })},
	{route: "GET /api/v1/search", reads: asOfSearchReads("/api/v1/search")},
	{route: "GET /api/v1/search/results", reads: asOfSearchReads("/api/v1/search/results")},
	{route: "GET /api/v1/agents/{session_id}/answers", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/agents/" + asOfListenerSession + "/answers?" + url.Values{"since": {w.since}}.Encode()
	}), window: answersCursorWindow},
	{route: "GET /api/v1/asks/open", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/asks/open?project=" + asOfProject }), window: openAsksWindow},
	{route: "GET /api/v1/inbox", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/inbox?assignee=me" })},
})

var _ = AddThePlansAnswersRows([]string{
	"GET /api/v1/issues/{key}",
	"GET /api/v1/issues",
	"GET /api/v1/issues/resolve",
	"GET /api/v1/issues/{key}/events",
	"GET /api/v1/artifacts/{id}/events",
	"GET /api/v1/events/log",
	"GET /api/v1/issues/{key}/comments",
	"GET /api/v1/artifacts/{id}/comments",
	"GET /api/v1/comments/{id}",
	"GET /api/v1/issues/{key}/messages",
	"GET /api/v1/comments/{id}/history",
	"GET /api/v1/messages/{id}/history",
	"GET /api/v1/issues/{key}/messages/{id}",
	"GET /api/v1/messages/{id}",
	"GET /api/v1/issues/{key}/asks",
	"GET /api/v1/artifacts/{id}/asks",
	"GET /api/v1/asks/{id}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/artifacts/{id}/text",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v1/search",
	"GET /api/v1/search/results",
	"GET /api/v1/agents/{session_id}/answers",
	"GET /api/v1/asks/open",
	"GET /api/v1/inbox",
})

var _ = AddCredentialCreationRows(map[string][]string{
	"POST /api/v1/me/agent-tokens":                    nil,
	"PATCH /api/v1/me/agent-tokens/{id}":              nil,
	"POST /api/v1/credential-requests/machine-lookup": nil,
	"POST /api/v1/credential-requests/{id}/approve":   nil,
	"POST /api/v1/credential-requests/{id}/deny":      nil,
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v1/artifacts/{id}":                             byID("v1", "", nil),
	"PATCH /api/v1/artifacts/{id}":                           byID("v1", "", rename),
	"POST /api/v1/artifacts/{id}/approval-requests":          byID("v1", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"GET /api/v1/artifacts/{id}/asks":                        byID("v1", "/asks", nil),
	"POST /api/v1/artifacts/{id}/asks":                       byID("v1", "/asks", fixed(walkAsk)),
	"GET /api/v1/artifacts/{id}/blocks":                      byID("v1", "/blocks", nil),
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           byID("v1", "/blocks/{block_id}", nil),
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     byID("v1", "/blocks/{block_id}/keep", fixed(map[string]any{"text_sha256": walkDigest})),
	"GET /api/v1/artifacts/{id}/changes":                     byID("v1", "/changes?from=1&to=2", nil),
	"GET /api/v1/artifacts/{id}/comments":                    byID("v1", "/comments", nil),
	"POST /api/v1/artifacts/{id}/comments":                   byID("v1", "/comments", fixed(walkComment)),
	"POST /api/v1/artifacts/{id}/edits":                      byID("v1", "/edits", fixed(walkEdit)),
	"GET /api/v1/artifacts/{id}/events":                      byID("v1", "/events?limit=200", nil),
	"POST /api/v1/artifacts/{id}/plan-reviews":               byID("v1", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v1/artifacts/{id}/rebuild":                    byID("v1", "/rebuild", fixed(map[string]any{})),
	"GET /api/v1/artifacts/{id}/references":                  byID("v1", "/references", nil),
	"GET /api/v1/artifacts/{id}/reviews":                     byID("v1", "/reviews", nil),
	"POST /api/v1/artifacts/{id}/reviews":                    byID("v1", "/reviews", fixed(walkReview)),
	"GET /api/v1/artifacts/{id}/spec-form":                   byID("v1", "/spec-form", nil),
	"GET /api/v1/artifacts/{id}/subscribers":                 byID("v1", "/subscribers", nil),
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": byID("v1", "/subscribers/ses-walk-0123456789", nil),
	"GET /api/v1/artifacts/{id}/text":                        byID("v1", "/text", nil),
	"POST /api/v1/artifacts/{id}/versions":                   byID("v1", "/versions", fixed(walkVersion)),
	"GET /api/v1/artifacts/{id}/versions/{number}":           byID("v1", "/versions/1", nil),
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  byID("v1", "/versions/2/reviews", fixed(walkReview)),

	"GET /api/v1/issues/{key}/artifacts/{slug}":                   bySlug(deletedIssueDocument, "", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":            bySlug(deletedIssueDocument, "/blocks", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":              bySlug(deletedIssueDocument, "/text", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedIssueDocument, "/versions/1", nil),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":            bySlug(deletedIssueDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":         bySlug(deletedIssueDocument, "/versions", fixed(walkVersion)),
	// A dry run, so the walk writes nothing should the conversion take the document; design.md is
	// no pre-mortem, and the delete's refusal comes before the document's text is read.
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": bySlug(deletedIssueDocument, "/premortem-convert",
		fixed(map[string]any{"prevented_by": []any{}, "dry_run": true})),
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   bySlug(deletedProjectDocument, "", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            bySlug(deletedProjectDocument, "/blocks", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              bySlug(deletedProjectDocument, "/text", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           bySlug(deletedProjectDocument, "/summary", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedProjectDocument, "/versions/1", nil),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            bySlug(deletedProjectDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         bySlug(deletedProjectDocument, "/versions", fixed(walkVersion)),

	"GET /api/v1/issues/{key}/artifacts":    sentAt(issueDocument, issueTarget("v1", "/artifacts"), nil),
	"GET /api/v1/projects/{key}/artifacts":  sentAt(bothDocuments, projectTarget("v1", "/artifacts"), nil),
	"GET /api/v1/issues/{key}":              sentAt(issueDocument, issueTarget("v1", ""), nil),
	"GET /api/v1/issues/{key}/summary":      sentAt(issueDocument, issueTarget("v1", "/summary"), nil),
	"POST /api/v1/issues/{key}/artifacts":   sentAt(issueDocument, issueTarget("v1", "/artifacts"), upload),
	"POST /api/v1/projects/{key}/artifacts": sentAt(projectOnly, projectTarget("v1", "/artifacts"), upload),

	"POST /api/v1/comments/{id}/accept": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/accept"
	}, fixed(map[string]any{})),
	"POST /api/v1/comments/{id}/reject": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/reject"
	}, fixed(map[string]any{})),
	"GET /api/v1/issues/{key}/decisions": sentAt(decisionsOnly, issueTarget("v1", "/decisions"), nil),
	"GET /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, nil),
	"PUT /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, fixed(map[string]any{"version": 1})),
	"GET /api/v1/references/questions": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references/questions?kind=artifact&id=" + s.artifact.ID
	}, nil),
	"GET /api/v1/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/issues/{key}/references": sentAt(issueDocument, issueTarget("v1", "/references"), nil),
	"GET /api/v1/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/people/{login}/nodes":  sentAt(issueDocument, fixedTarget("/api/v1/people/alice/nodes"), nil),
	"GET /api/v1/issues/{key}/comments": sentAt(issueDocument, issueTarget("v1", "/comments"), nil),
	"GET /api/v1/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v1", "/asks"), nil),
	"GET /api/v1/issues/{key}/results":  sentAt(issueDocument, issueTarget("v1", "/results"), nil),
	"GET /api/v1/search":                sentAt(bothDocuments, nil, nil),
	"GET /api/v1/search/results":        sentAt(bothDocuments, nil, nil),
	"GET /api/v1/projects/{key}/related": sentAt(bothDocuments,
		projectTarget("v1", "/related?title=The+marbled+"+deletedSearchWord+"&text=The+marbled+"+deletedSearchWord+"+counts."), nil),
	"POST /api/v1/projects/{key}/related": sentAt(bothDocuments, projectTarget("v1", "/related"), fixed(relatedText)),

	"PATCH /api/v1/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded?"})),
	// The ask transitions are sent to the document's block ask: each is refused for the deleted
	// document before the ask's state is read (transitionAskTx).
	"POST /api/v1/asks/{id}/answer": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/answer" },
		fixed(map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v1/asks/{id}/decline": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/decline" },
		fixed(map[string]any{"note": "The walk declines it."})),
	"POST /api/v1/asks/{id}/resolve": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/resolve" },
		fixed(map[string]any{"kind": "resolved", "reason": "The walk resolves it."})),
	"POST /api/v1/issues/{key}/comments": sentAt(issueDocument, issueTarget("v1", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
	"POST /api/v1/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v1", "/asks"), anchored(walkAsk)),
	// A new lens on the deleted document, and a finding and a risk under the pre-mortem alice
	// invoked on it before its delete (refuseDeletedDocumentParents).
	"POST /api/v1/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v1", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v1/issues/{key}/nodes/{id}/findings": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.lens, "findings")
	}, fixed(map[string]any{"text": "A finding the walk adds."})),
	"POST /api/v1/issues/{key}/risks": sentAt(issueDocument, issueTarget("v1", "/risks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"lens": s.lens, "heading": "The walk stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}),
	// The state and the settle of the deleted document's own node, and a pointer out of the
	// pre-mortem alice invoked on it before its delete (refuseDeletedStandingDocument): the settle
	// is refused before it reads that the node is not proposed, and the pointer before the store
	// holds a pre-mortem's kind to pre-mortem.
	"POST /api/v1/issues/{key}/nodes/{id}/state": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.ref, "state")
	}, fixed(map[string]any{"state": graphstore.StateOvertaken})),
	"POST /api/v1/issues/{key}/nodes/{id}/settle": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.ref, "settle")
	}, fixed(map[string]any{})),
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.lens, "pointers")
	}, fixed(map[string]any{"kind": graphstore.TupleHasKind, "action": pointerRetarget, "from": graphstore.LensKindPreMortem, "to": "trade-off"})),
})

var _ = AddDeletedListings(map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v1/issues/{key}/artifacts":   {listedIn(""), true},
	"GET /api/v1/projects/{key}/artifacts": {listedIn(""), true},
	"GET /api/v1/issues/{key}":             {listedIn("artifacts"), true},
	"GET /api/v1/issues/{key}/summary":     {listedIn("documents"), true},
	"GET /api/v1/issues/{key}/decisions":   {decisionsListed, true},
	"GET /api/v1/search":                   {documentHit, true},
	"GET /api/v1/search/results":           {documentHit, true},
	"GET /api/v1/projects/{key}/related":   {documentHit, true},
	"POST /api/v1/projects/{key}/related":  {documentHit, true},
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	// A document by its id, at /api/v1.
	"DELETE /api/v1/artifacts/{id}":                          answerDelete,
	"GET /api/v1/artifacts/{id}":                             answer410,
	"PATCH /api/v1/artifacts/{id}":                           answer410,
	"POST /api/v1/artifacts/{id}/approval-requests":          answer410,
	"GET /api/v1/artifacts/{id}/asks":                        answerLive,
	"POST /api/v1/artifacts/{id}/asks":                       answer410,
	"GET /api/v1/artifacts/{id}/blocks":                      answer410,
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           answer410,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     answer410,
	"GET /api/v1/artifacts/{id}/changes":                     answer410,
	"GET /api/v1/artifacts/{id}/comments":                    answerLive,
	"POST /api/v1/artifacts/{id}/comments":                   answer410,
	"POST /api/v1/artifacts/{id}/edits":                      answer410,
	"GET /api/v1/artifacts/{id}/events":                      answerLive,
	"POST /api/v1/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v1/artifacts/{id}/rebuild":                    answer410,
	"GET /api/v1/artifacts/{id}/references":                  answerLive,
	"GET /api/v1/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v1/artifacts/{id}/reviews":                    answer410,
	"GET /api/v1/artifacts/{id}/spec-form":                   answer410,
	"GET /api/v1/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": answer410,
	"GET /api/v1/artifacts/{id}/text":                        answer410,
	"POST /api/v1/artifacts/{id}/versions":                   answer410,
	"GET /api/v1/artifacts/{id}/versions/{number}":           answer410,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  answer410,

	// A document by its slug or its filename, which /api/v1 alone serves.
	"GET /api/v1/issues/{key}/artifacts/{slug}":                     answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":              answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":  answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         answer410,

	// The lists of an issue's and a project's documents, and the reads of an issue that list
	// them. An upload under the name or the slug of a deleted document is refused, since the
	// name stays held.
	"GET /api/v1/issues/{key}/artifacts":    answerListed,
	"GET /api/v1/projects/{key}/artifacts":  answerListed,
	"GET /api/v1/issues/{key}":              answerListed,
	"GET /api/v1/issues/{key}/summary":      answerListed,
	"POST /api/v1/issues/{key}/artifacts":   answer410,
	"POST /api/v1/projects/{key}/artifacts": answer410,

	// The routes keyed by something else that reach a document. A suggestion's accept or reject
	// writes its document. A reader's mark of a document is the document's. GET
	// /api/v1/references/questions reads the text of the document's latest version.
	"POST /api/v1/comments/{id}/accept":   answer410,
	"POST /api/v1/comments/{id}/reject":   answer410,
	"GET /api/v1/issues/{key}/decisions":  answerListed,
	"GET /api/v1/me/documents/{id}/read":  answer410,
	"PUT /api/v1/me/documents/{id}/read":  answer410,
	"GET /api/v1/references/questions":    answer410,
	"GET /api/v1/references":              answerLive,
	"GET /api/v1/issues/{key}/references": answerLive,
	"GET /api/v1/block-links":             answerLive,
	"GET /api/v1/reference-targets":       answerLive,
	"GET /api/v1/people/{login}/nodes":    answerLive,
	"GET /api/v1/issues/{key}/comments":   answerLive,
	"GET /api/v1/issues/{key}/asks":       answerLive,
	"GET /api/v1/issues/{key}/results":    answerLive,
	"GET /api/v1/search":                  answerListed,
	"GET /api/v1/search/results":          answerListed,
	"GET /api/v1/projects/{key}/related":  answerListed,
	"POST /api/v1/projects/{key}/related": answerListed,

	// The writes that reach a document through what they name, which answer 410 where that
	// document is deleted. An ask's transition (an answer, a change of answer, a decline, a
	// resolution) writes the document that holds the ask's block (transitionAskTx), an ask's
	// reword rewrites that block (rewordAsk). A comment
	// create or an ask create whose anchor names a document writes its mark into that document
	// (resolveAnchor). A lens invoked on a document, and a finding or a risk under a lens that
	// stands on one or on one of its blocks, is a node written under that document
	// (refuseDeletedDocumentParents); the state, the settle and a pointer out of the document's own
	// node, or of a node whose part_of walk ends at it, write on that document
	// (refuseDeletedStandingDocument).
	"POST /api/v1/asks/{id}/answer":                 answer410,
	"POST /api/v1/asks/{id}/decline":                answer410,
	"POST /api/v1/asks/{id}/resolve":                answer410,
	"PATCH /api/v1/asks/{id}":                       answer410,
	"POST /api/v1/issues/{key}/comments":            answer410,
	"POST /api/v1/issues/{key}/asks":                answer410,
	"POST /api/v1/issues/{key}/lenses":              answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/findings": answer410,
	"POST /api/v1/issues/{key}/risks":               answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/state":    answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":   answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": answer410,
})

var _ = AddDocumentReachingRoutes([]string{
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/issues/{key}",
	"GET /api/v1/issues/{key}/summary",
	"POST /api/v1/issues/{key}/artifacts",
	"POST /api/v1/projects/{key}/artifacts",
	"POST /api/v1/comments/{id}/accept",
	"POST /api/v1/comments/{id}/reject",
	"GET /api/v1/issues/{key}/decisions",
	"GET /api/v1/me/documents/{id}/read",
	"PUT /api/v1/me/documents/{id}/read",
	"GET /api/v1/references/questions",
	"GET /api/v1/references",
	"GET /api/v1/issues/{key}/references",
	"GET /api/v1/block-links",
	"GET /api/v1/reference-targets",
	"GET /api/v1/people/{login}/nodes",
	"GET /api/v1/issues/{key}/comments",
	"GET /api/v1/issues/{key}/asks",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v1/search",
	"GET /api/v1/search/results",
	"GET /api/v1/projects/{key}/related",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/decline",
	"POST /api/v1/asks/{id}/resolve",
	"PATCH /api/v1/asks/{id}",
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v1/issues/{key}/lenses",
	"POST /api/v1/issues/{key}/nodes/{id}/findings",
	"POST /api/v1/issues/{key}/risks",
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"POST /api/v1/issues/{key}/nodes/{id}/pointers",
})

var _ = AddV1TaggedReads([]string{
	"GET /api/v1/agents",
	"GET /api/v1/credential-requests",
	"GET /api/v1/inbox",
})

var _ = AddV1ActionWordPaths([]string{
	"DELETE /api/v1/me/asks/{id}/snooze",
	"GET /api/v1/comments/{id}/history",
	"GET /api/v1/issues/resolve",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest",
	"GET /api/v1/me/documents/{id}/read",
	"GET /api/v1/messages/{id}/history",
	"GET /api/v1/priorities/{id}/history",
	"GET /api/v1/search",
	"GET /api/v1/search/coverage",
	"GET /api/v1/search/results",
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
	"POST /api/v1/artifacts/{id}/rebuild",
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/decline",
	"POST /api/v1/asks/{id}/resolve",
	"POST /api/v1/comments/{id}/accept",
	"POST /api/v1/comments/{id}/reject",
	"POST /api/v1/comments/{id}/reopen",
	"POST /api/v1/comments/{id}/reply",
	"POST /api/v1/comments/{id}/resolve",
	"POST /api/v1/credential-grants/{id}/revoke",
	"POST /api/v1/credential-requests/machine-lookup",
	"POST /api/v1/credential-requests/{id}/approve",
	"POST /api/v1/credential-requests/{id}/deny",
	"POST /api/v1/credential-requests/{id}/dismiss",
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"POST /api/v1/machine-logins/{id}/revoke",
	"POST /api/v1/me/inbox/dismiss",
	"POST /api/v1/me/inbox/read",
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
	"POST /api/v1/messages/{id}/reply",
	"POST /api/v1/projects/{key}/architecture-source/sync",
	"POST /api/v1/projects/{key}/architecture-sources/sync",
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	"POST /api/v1/results/{id}/retract",
	"POST /api/v1/signins/{id}/revoke",
	"PUT /api/v1/me/asks/{id}/snooze",
	"PUT /api/v1/me/documents/{id}/read",
	"PUT /api/v1/me/threads/{id}/read",
})

var _ = AddOtherKindAnswers(map[string]string{
	"GET /api/v1/issues/{key}/artifacts/{slug}":                     "200 with the project document's row, versions and approval",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              "200 with the project document's blocks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                "200 with the project document's markdown and asks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   "200 with that version of the project document",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":              "200, the edit stored as the project document's next version",
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":           "201, a named version of the project document",
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   "200 with the issue's spec's row, versions and approval",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            "200 with the spec's blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           "200 with the spec's id, project, slug, name, kind and latest version",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              "200 with the spec's markdown",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": "200 with that version of the spec",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            "200, the edit stored as the spec's next version",
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         "201, a named version of the spec",
})

var _ = AddP0IssueWrites(map[string]p0IssueWrite{
	"POST /api/v1/issues":        p0Create("/api/v1"),
	"PATCH /api/v1/issues/{key}": p0Patch("/api/v1"),
})

var _ = AddP0PriorityFilters(map[string]string{
	"POST /api/v1/me/inbox/dismiss":         "its priority is a filter of the Inbox rows the dismissal reaches, and no issue's priority",
	"POST /api/v1/me/inbox/dismiss-by-type": "its priority is a filter of the Inbox rows the dismissal by type reaches, and no issue's priority",
	"POST /api/v1/me/inbox/read":            "its priority is a filter of the Inbox rows the mark-all reaches, and no issue's priority",
	"POST /api/v1/me/inbox/read-by-type":    "its priority is a filter of the Inbox rows the mark-all by type reaches, and no issue's priority",
})

var _ = AddResolvedP0Requests(map[string]func(t *testing.T, rig *legionStatusRig){
	"POST /api/v1/issues": func(t *testing.T, rig *legionStatusRig) {
		t.Helper()
		seed := rig.freshSeed(t)
		title, response := rig.fileChild(t, rig.credential(t, legionSharedToken).send, brokerTestProject, seed.a, holdsNoRole, nil)
		requireP0Refusal(t, response)
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
	},
	"PATCH /api/v1/issues/{key}": func(t *testing.T, rig *legionStatusRig) {
		t.Helper()
		shared := rig.credential(t, legionSharedToken)
		t.Run("a move of an issue with no priority under A", func(t *testing.T) {
			seed := rig.freshSeed(t)
			y, yc := rig.inheritingPair(t, seed, "Y", "")
			before := rig.readResolvedStates(t, y, yc)
			requireP0Refusal(t, shared.send(t, http.MethodPatch, "/api/v1/issues/"+y, map[string]any{"parent": seed.a}))
			rig.requireResolvedStatesKept(t, seed.issueNames, before)
		})
		t.Run("a clear of M2's own priority", func(t *testing.T) {
			seed := rig.freshSeed(t)
			before := rig.readResolvedStates(t, seed.m2, seed.m2c)
			requireP0Refusal(t, shared.send(t, http.MethodPatch, "/api/v1/issues/"+seed.m2, map[string]any{"priority": nil}))
			rig.requireResolvedStatesKept(t, seed.issueNames, before)
		})
	},
})

var _ = AddResolvedP0Filters(map[string]string{
	"POST /api/v1/me/inbox/dismiss":         "its priority is a filter of the Inbox rows the dismissal reaches, and it takes no parent",
	"POST /api/v1/me/inbox/dismiss-by-type": "its priority is a filter of the Inbox rows the dismissal by type reaches, and it takes no parent",
	"POST /api/v1/me/inbox/read":            "its priority is a filter of the Inbox rows the mark-all reaches, and it takes no parent",
	"POST /api/v1/me/inbox/read-by-type":    "its priority is a filter of the Inbox rows the mark-all by type reaches, and it takes no parent",
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v1/github/app-installation/{owner}/{repo}":                 "a GitHub App private key",
	"GET /api/v1/delivery/runs/{id}":                                     "a delivery run",
	"GET /api/v1/issues/{key}/subscribers":                               "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/artifacts/{id}/subscribers":                             "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents":                                                 "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest":                   "a handoff",
	"GET /api/v1/handoffs/{id}":                                          "a handoff",
	"GET /api/v1/going/requests/{id}/stream":                             "a going request's answer run",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   "a session's own document",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": "a session's own document",
	"GET /api/v1/broadcasts/{id}":                                        "a broadcast",
	"GET /api/v1/credential-grants":                                      "the agent-secrets broker",
	"GET /api/v1/machine-logins":                                         "the agent-secrets broker",
	"GET /api/v1/signins":                                                "the agent-secrets broker",
	"GET /api/v1/projects/{key}/results":                                 "a stored result of a spec check, which a CI run's results token or Dispatch's read of a CI-results run writes, and the commit it is read by (?commit=)",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail":                 "a repository the merge window serves (DISPATCH_MERGE_WINDOW_REPOS)",
})

var _ = AddGrowingReads(map[string]func(answered []byte) (string, bool){
	"GET /api/v1/events/log":            eventLogBound,
	"GET /api/v1/issues/{key}/events":   eventFeedBound,
	"GET /api/v1/artifacts/{id}/events": eventFeedBound,
})

var _ = AddUnknownIDRouteProbes(map[string]unknownIDRouteProbe{
	"PATCH /api/v1/asks/{id}": {body: map[string]any{"question": "Which way?"}},
	// The hand-on reads who it hands the ask to before it reads the ask (the pool refuses a
	// second connection under the transaction), so its probe names a person who has signed in.
	"PUT /api/v1/asks/{id}/asked-of": {body: map[string]any{"asked_of": "alice"}},
	// The agree mark refuses a body that names no answer before it reads the ask.
	"PUT /api/v1/asks/{id}/agreement": {body: map[string]any{"answer_event_id": 1, "agreed": true}},
	"POST /api/v1/asks/{id}/resolve":  {body: map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	// The route judges a snooze against the database's now() (putAskSnooze), so the snooze is set
	// past the run on that clock.
	"PUT /api/v1/me/asks/{id}/snooze": {at: func(t *testing.T, database queryer) any {
		return map[string]any{"snoozed_until": databaseNow(t, database).Add(pastTheRun).UTC().Format(time.RFC3339)}
	}},
	"PATCH /api/v1/comments/{id}":                            {body: map[string]any{"body": "A remark."}},
	"POST /api/v1/comments/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/comments/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"PATCH /api/v1/messages/{id}":                            {body: map[string]any{"body": "A corrected message."}},
	"POST /api/v1/messages/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {bearer: true},
	"POST /api/v1/messages/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"POST /api/v1/artifacts/{id}/rebuild":                    {body: map[string]any{}},
	"PATCH /api/v1/artifacts/{id}":                           {body: map[string]any{"name": "Launch notes"}},
	"POST /api/v1/artifacts/{id}/versions":                   {body: map[string]any{"summary": "A named version"}},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     {body: map[string]any{"text_sha256": strings.Repeat("0", 64)}},
	"PUT /api/v1/me/documents/{id}/read":                     {body: map[string]any{"version": 1}},
})

var _ = AddDueDateChecks([]dueDateCheck{
	{
		name: "GET /api/v1/issues",
		run: func(t *testing.T, issue dueDateIssue) {
			// unpaged
			unpaged := dispatchRequest(t, issue.handler, http.MethodGet, "/api/v1/issues?project=ACME", nil, "alice")
			if unpaged.Code != http.StatusOK {
				t.Fatalf("unpaged: status=%d body=%s", unpaged.Code, unpaged.Body.String())
			}
			assertDueDateMember(t, issue.findRow(t, decodeBody[[]map[string]json.RawMessage](t, unpaged), "v1 unpaged"), issue.want, "GET /api/v1/issues unpaged")

			// paged
			issue.checkPage(t, dispatchRequest(t, issue.handler, http.MethodGet, "/api/v1/issues?project=ACME&limit=10&offset=0", nil, "alice"), "issues", "GET /api/v1/issues paged")

			// pinned
			pinned := dispatchRequest(t, issue.handler, http.MethodGet, "/api/v1/issues?project=ACME&pinned=true", nil, "alice")
			if pinned.Code != http.StatusOK {
				t.Fatalf("pinned: status=%d body=%s", pinned.Code, pinned.Body.String())
			}
			assertDueDateMember(t, issue.findRow(t, decodeBody[[]map[string]json.RawMessage](t, pinned), "v1 pinned"), issue.want, "GET /api/v1/issues pinned")

			// pinned paged
			issue.checkPage(t, dispatchRequest(t, issue.handler, http.MethodGet, "/api/v1/issues?project=ACME&pinned=true&limit=10&offset=0", nil, "alice"), "issues", "GET /api/v1/issues pinned paged")

			// at a past time (as_of)
			atCut := dispatchRequest(t, issue.handler, http.MethodGet, withAsOf(t, "/api/v1/issues?project=ACME", issue.cut), nil, "alice")
			if atCut.Code != http.StatusOK {
				t.Fatalf("as_of: status=%d body=%s", atCut.Code, atCut.Body.String())
			}
			assertDueDateMember(t, issue.findRow(t, decodeBody[[]map[string]json.RawMessage](t, atCut), "v1 as_of"), issue.want, "GET /api/v1/issues as_of")
		},
	},
	{
		name: "GET /api/v1/issues/{key}",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodGet, "/api/v1/issues/"+issue.key, nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "GET /api/v1/issues/{key}")
		},
	},
	{
		name: "POST /api/v1/issues",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "ACME", "title": "Created v1", "due_date": *issue.want, "force": true,
			}, "alice")
			if resp.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "POST /api/v1/issues")
		},
	},
	{
		name: "PATCH /api/v1/issues/{key}",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPatch, "/api/v1/issues/"+issue.key, map[string]any{
				"title": "Patched v1",
			}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "PATCH /api/v1/issues/{key}")
		},
	},
	{
		name: "POST /api/v1/issues/{key}/claim",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/claim", map[string]any{}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "POST /api/v1/issues/{key}/claim")
		},
	},
	{
		name: "DELETE /api/v1/issues/{key}/claim",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodDelete, "/api/v1/issues/"+issue.key+"/claim", nil, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			assertDueDateMember(t, decodeBody[map[string]json.RawMessage](t, resp), issue.want, "DELETE /api/v1/issues/{key}/claim")
		},
	},
	{
		name: "POST /api/v1/issues/{key}/status-change",
		run: func(t *testing.T, issue dueDateIssue) {
			resp := dispatchRequest(t, issue.handler, http.MethodPost, "/api/v1/issues/"+issue.key+"/status-change", map[string]any{
				"status": "todo",
			}, "alice")
			if resp.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			envelope := decodeBody[map[string]json.RawMessage](t, resp)
			var topIssue map[string]json.RawMessage
			if err := json.Unmarshal(envelope["issue"], &topIssue); err != nil {
				t.Fatalf("decode issue: %v", err)
			}
			assertDueDateMember(t, topIssue, issue.want, "POST /api/v1/issues/{key}/status-change issue")
			var changed []map[string]json.RawMessage
			if err := json.Unmarshal(envelope["changed"], &changed); err != nil {
				t.Fatalf("decode changed: %v", err)
			}
			if len(changed) == 0 {
				t.Fatalf("status-change returned empty changed")
			}
			var stepIssue map[string]json.RawMessage
			if err := json.Unmarshal(changed[0]["issue"], &stepIssue); err != nil {
				t.Fatalf("decode changed[0].issue: %v", err)
			}
			assertDueDateMember(t, stepIssue, issue.want, "POST /api/v1/issues/{key}/status-change changed[0].issue")
		},
	},
})

var _ = AddDelegationOperationRows(map[string]bool{
	"POST /api/v1/issues/{key}/comments":   true,
	"POST /api/v1/artifacts/{id}/comments": true,
	"POST /api/v1/comments/{id}/reply":     true,
	"POST /api/v1/issues/{key}/messages":   true,
	"POST /api/v1/messages/{id}/reply":     true,
	"POST /api/v1/comments/{id}/resolve":   true,
})

var _ = AddDelegationComputationRows(map[string]bool{
	"POST /api/v1/markdown/round-trip":          true,
	"POST /api/v1/markdown/file-round-trip":     true,
	"POST /api/v1/projects/{key}/related":       true,
	"POST /api/v1/issues/{key}/results/dry-run": true,
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	"POST /api/v1/projects/{key}/related": {
		target: "/api/v1/projects/$project/related",
		body:   relatedAsked,
		why:    "a read served over POST, which the read drive's registry of GET rows does not hold",
	},
	// The drive asks the related check of a project holding no work, which answers no item; this
	// walk asks it of the project the seed writes, so the check has items to offer.
	"GET /api/v1/projects/{key}/related": {
		target: "/api/v1/projects/$project/related?title=The+ledger+and+the+rows+of+its+page" +
			"&text=Which+ledger+posts+each+row%2C+and+which+ledger+does+the+page+draw+its+rows+from%3F",
		why: "the drive reads the related check of a project with no work at all, which offers no item",
	},
	// A read of one post answers the block its post replies to, and the drive names a thread's
	// root, which replies to none; the reply beside it is the post that names a block. GET
	// /api/v1/messages/{id} is not here: it answers the thread's root whatever message its path
	// names (readableThreadAs), so no target of it answers a reply.
	"GET /api/v1/comments/{id}": {also: []string{"/api/v1/comments/$blockReply", "/api/v1/comments/$pieceReply"},
		why: "the drive names a thread root, which answers no reply_block"},
	"GET /api/v1/issues/{key}/messages/{id}": {also: []string{"/api/v1/issues/$issue/messages/$blockReplyMessage"},
		why: "the drive names a thread root, which answers no reply_block"},
	// The blocks and the kept bodies of the comment whose body ends with an agent's footer
	// (agentFooter), which a body draws as nothing and a document keeps: the drive names a
	// comment holding none, whose every block and kept body reads the same in either mode. The
	// blocks of the comment whose second block starts with a U+FEFF, too, which a piece reads as
	// text (pieceFields).
	"GET /api/v1/comments/{id}/blocks": {also: []string{"/api/v1/comments/$footerComment/blocks", "/api/v1/comments/$pieceComment/blocks"},
		why: "the drive names a comment whose body holds no HTML and no U+FEFF, which reads alike in both modes and as a whole text or a piece"},
	"GET /api/v1/comments/{id}/history": {also: []string{"/api/v1/comments/$footerComment/history"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
	// An ask is answered or resolved and never both, so the read of one ask reads each.
	"GET /api/v1/asks/{id}": {also: []string{"/api/v1/asks/$resolvedAsk"}, why: "the drive names an answered ask, which carries no resolution"},
	// A listing of one priority's issues, advances=<id> with no other filter, is answered by a
	// statement and a read of its own (readPriorityPage) once priority_members is filled, which
	// newStoredTextWorld's fills are, and the drive reads the listing of a project. The target names
	// the priority alone: read as it asks, it is the listing of that priority's issues, and its limit
	// variant (shapeVariants) is the page.
	"GET /api/v1/issues": {also: []string{"/api/v1/issues?advances=$priority"},
		why: "the drive reads the listing of a project, and a listing of one priority's issues is answered by a read of its own"},
	// The lenses the seed writes stand on the spec, and the drive reads the lenses on the issue,
	// which holds none. The read answers a lens whole only where on names the lens itself, so
	// each of the two is read too: the trade-off with its finding and the pre-mortem with its risk.
	"GET /api/v1/lenses": {also: []string{"/api/v1/lenses?on=$specRef", "/api/v1/lenses?on=$lensRef", "/api/v1/lenses?on=$premortemRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	// A reference target's name carries a tree only where it names a node of the node-model kinds
	// (nameTreeKinds), and the drive names an issue and a document.
	"GET /api/v1/reference-targets": {also: []string{"/api/v1/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
})

var _ = AddShapeVariants(map[string][]readVariant{
	"GET /api/v1/issues": {{name: "limit=50", query: "limit=50"}},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v1/agents/{session_id}/artifacts":        {"[].approval.reason": noDocumentInAConversation},
	"GET /api/v1/agents/{session_id}/artifacts/{slug}": {"approval.reason": noDocumentInAConversation},
	"GET /api/v1/agents/{session_id}/answers": {
		"changed.[].ask.question": noAfterInTheWalk,
		"changed.[].selected":     noAfterInTheWalk,
		"changed.[].text":         noAfterInTheWalk,
	},
	"GET /api/v1/agents/{session_id}/messages": {"[].message.reply_block.text": noBlockAboveARoot},
	"GET /api/v1/issues/{key}/messages": {
		"[].message.reply_block.text":         noBlockAboveARoot,
		"threads.[].message.reply_block.text": noBlockAboveARoot,
	},
	"GET /api/v1/messages/{id}":         {"message.reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v1/issues/{key}/comments": {"threads.[].comment.reply_block.text": noBlockAboveARoot},
	"GET /api/v1/broadcasts/{id}":       {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
	"GET /api/v1/inbox": {
		"[].answer.selected":            noAnswerOnAnOpenAsk,
		"[].answer.text":                noAnswerOnAnOpenAsk,
		"[].resolution.reason":          noAnswerOnAnOpenAsk,
		"[].thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"[].thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
	"GET /api/v1/issues/{key}": {
		"open_asks.[].answer.selected":   noAnswerOnAnOpenAsk,
		"open_asks.[].answer.text":       noAnswerOnAnOpenAsk,
		"open_asks.[].resolution.reason": noAnswerOnAnOpenAsk,
	},
	"GET /api/v1/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].rewrite.original.body":                           noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].description":         noRewriteOnTheseAsks,
		"open_questions.[].rewrite.original.options.[].label":               noRewriteOnTheseAsks,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v1/issues/{key}/references":   {"members.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v1/artifacts/{id}/references": {"outgoing.[].artifact.approval.reason": noTextOnACitedDocument},
	"GET /api/v1/projects/{key}/related": {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	"POST /api/v1/projects/{key}/related": {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	{route: "GET /api/v1", class: noVersion, handler: "(*server).getRouteIndex"},
	{route: "GET /api/v1/agents", class: noVersion, handler: "(*server).listAgents"},
	{route: "GET /api/v1/agents/known", class: noVersion, handler: "(*server).listKnownSessions"},
	{route: "GET /api/v1/agents/{session_id}/answers", class: noVersion, handler: "(*server).listSessionAnswers"},
	{route: "GET /api/v1/agents/{session_id}/artifacts", class: returnsVersionText, handler: "(*server).listAgentArtifacts"},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	// An agent conversation holds no document (artifacts.go), so this twin stays a file read of the version, with no parse of its blocks (serveArtifactVersion).
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", class: returnsVersionText, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessages"},
	{route: "GET /api/v1/artifacts/{id}", class: returnsVersionText, handler: "(*server).getArtifact"},
	// Calls documentOwnerForHandler -> loadArtifact (runs artifactVersionsStatement, discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/asks", class: versionMetadata, handler: "(*server).listArtifactAsks"},
	// Refuses as_of (asOfNoHistory), so artifactBlocksAtTheCut/versionAtTheCut is unreachable; loadArtifact reads and discards artifact.Versions, and live blocks come from Docs.Blocks.
	{route: "GET /api/v1/artifacts/{id}/blocks", class: versionMetadata, handler: "(*server).getArtifactBlocks"},
	// Calls loadArtifactForRequest -> loadArtifact (discards artifact.Versions) and Docs.BlockPath on live tree.
	{route: "GET /api/v1/artifacts/{id}/blocks/{block_id}", class: versionMetadata, handler: "(*server).getArtifactBlockPath"},
	{route: "GET /api/v1/artifacts/{id}/changes", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactChanges"},
	// Calls documentOwnerForHandler -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactComments"},
	// Reads the artifact.version event diff appended by POST /api/v1/artifacts/{id}/versions (also runs loadArtifact via documentOwnerForHandler).
	{route: "GET /api/v1/artifacts/{id}/events", class: returnsVersionText, handler: "(*server).listArtifactEvents"},
	// Handler calls refs.Outgoing (versions.SizeOf) and returns cited artifacts' version sizes.
	{route: "GET /api/v1/artifacts/{id}/references", class: returnsVersionText, handler: "(*server).getArtifactReferences"},
	// Calls loadArtifact (discards artifact.Versions) and loadReviews on artifact_reviews.
	{route: "GET /api/v1/artifacts/{id}/reviews", class: versionMetadata, handler: "(*server).listArtifactReviews"},
	{route: "GET /api/v1/artifacts/{id}/spec-form", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactSpecForm"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v1/artifacts/{id}/subscribers", class: versionMetadata, handler: "(*server).listArtifactSubscribers"},
	{route: "GET /api/v1/artifacts/{id}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactTextByID"},
	{route: "GET /api/v1/artifacts/{id}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/asks/open", class: noVersion, handler: "(*server).listOpenAsks"},
	{route: "GET /api/v1/asks/{id}", class: noVersion, handler: "(*server).getAsk"},
	{route: "GET /api/v1/asks/{id}/followers", class: noVersion, handler: "(*server).listAskFollowers"},
	// Calls refs.Node("artifact") and refs.BlockLinks -> resolveNodes -> loadArtifactNodes/loadBlockNodes (v.authors, v.created_at).
	{route: "GET /api/v1/block-links", class: versionMetadata, handler: "(*server).getBlockLinks"},
	{route: "GET /api/v1/broadcasts", class: noVersion, handler: "(*server).listBroadcasts"},
	{route: "GET /api/v1/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v1/ci-reconcile/passes", class: noVersion, handler: "(*server).listCIReconcilePasses"},
	{route: "GET /api/v1/comments/{id}", class: noVersion, handler: "(*server).getComment"},
	{route: "GET /api/v1/comments/{id}/blocks", class: noVersion, handler: "(*server).getCommentBlocks"},
	{route: "GET /api/v1/comments/{id}/history", class: noVersion, handler: "(*server).getCommentHistory"},
	{route: "GET /api/v1/credential-grants", class: noVersion, handler: "(*server).listCredentialGrants"},
	{route: "GET /api/v1/credential-requests", class: noVersion, handler: "(*server).listCredentialPending"},
	{route: "GET /api/v1/credentials/capabilities", class: noVersion, handler: "(*server).getCredentialCapabilities"},
	{route: "GET /api/v1/dashboard/builds", class: noVersion, handler: "(*server).getDashboardBuilds"},
	{route: "GET /api/v1/delivery/runs/{id}", class: noVersion, handler: "(*server).getDeliveryRun"},
	{route: "GET /api/v1/deploys", class: noVersion, handler: "(*server).listDeploys"},
	{route: "GET /api/v1/events/log", class: noVersion, handler: "(*server).listEventLog"},
	{route: "GET /api/v1/github/app-installation/{owner}/{repo}", class: noVersion, handler: "(*server).getAppInstallation"},
	{route: "GET /api/v1/going/capability", class: noVersion, handler: "(*server).getGoingCapability"},
	{route: "GET /api/v1/going/catalogue", class: noVersion, handler: "(*server).getGoingCatalogue"},
	{route: "GET /api/v1/going/requests/{id}/stream", class: noVersion, handler: "(*server).streamGoingAnswer"},
	{route: "GET /api/v1/handoffs/{id}", class: noVersion, handler: "(*server).getHandoff"},
	{route: "GET /api/v1/inbox", class: noVersion, handler: "(*server).listInbox"},
	// At ?as_of= (asOfAnswers) it calls readIssueListing -> issueSummariesAtTheCut -> tasksAtTheCut (v.markdown).
	{route: "GET /api/v1/issues", class: returnsVersionText, handler: "(*server).listIssues"},
	{route: "GET /api/v1/issues/resolve", class: noVersion, handler: "(*server).resolveIssue"},
	// At ?as_of= returns the task counts at the cut (tasksAtTheCut); also returns artifacts[].versions[].size via readIssueDetails -> artifactVersionsStatement, as the artifact reads do.
	{route: "GET /api/v1/issues/{key}", class: returnsVersionText, handler: "(*server).getIssue"},
	{route: "GET /api/v1/issues/{key}/artifacts", class: returnsVersionText, handler: "(*server).listArtifacts"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	// Refuses as_of (asOfNoHistory), so VersionAskedText is unreachable; reaches storedText, versionOfText and storedAskedText.
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/issues/{key}/asks", class: noVersion, handler: "(*server).listIssueAsks"},
	{route: "GET /api/v1/issues/{key}/collaborators", class: noVersion, handler: "(*server).getIssueCollaborators"},
	{route: "GET /api/v1/issues/{key}/comments", class: noVersion, handler: "(*server).listComments"},
	// issueConstraintsQuery reads graph_tuples and graph_nodes (and artifacts through the constraint predicate's StaleSQL); requireIssueExists reads issues.
	{route: "GET /api/v1/issues/{key}/constraints", class: noVersion, handler: "(*server).listIssueConstraints"},
	{route: "GET /api/v1/issues/{key}/coverage", class: noVersion, handler: "(*server).getIssueCoverage"},
	{route: "GET /api/v1/issues/{key}/decisions", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getIssueDecisions"},
	{route: "GET /api/v1/issues/{key}/events", class: noVersion, handler: "(*server).listIssueEvents"},
	{route: "GET /api/v1/issues/{key}/handoffs", class: noVersion, handler: "(*server).listHandoffs"},
	{route: "GET /api/v1/issues/{key}/handoffs/bodies", class: noVersion, handler: "(*server).getHandoffBodies"},
	{route: "GET /api/v1/issues/{key}/handoffs/{phase}/latest", class: noVersion, handler: "(*server).getLatestHandoff"},
	{route: "GET /api/v1/issues/{key}/legion", class: noVersion, handler: "(*server).getLegionIssue"},
	{route: "GET /api/v1/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessages"},
	{route: "GET /api/v1/issues/{key}/messages/{id}", class: noVersion, handler: "(*server).getMessage"},
	// Calls refs.ExcerptedNodes -> resolveNodes -> loadArtifactNodes/loadBlockNodes/loadAskNodes (v.authors, v.created_at) and loadReasoningNodes -> pinnedParentSQL (max(v.number)); a block's excerpt is document_blocks.excerpt. With Dispatch-Trees: 1, proposedFootnotes -> calledFootnotes reads the latest text of each document an excerpt that calls a footnote is cut from, with the schema version it declares (documentVersionAt -> TextWithSchemaVersion -> storedText), and parses it after its admission (footnoteParseOf).
	{route: "GET /api/v1/issues/{key}/proposed", class: parsesStoredVersion, handler: "(*server).listIssueProposed"},
	// Handler calls issueReferenceMembers -> loadArtifactsByRefKey (named columns, versionColumns/versions.SizeOf) and returns member versions' sizes.
	{route: "GET /api/v1/issues/{key}/references", class: returnsVersionText, handler: "(*server).getIssueReferences"},
	{route: "GET /api/v1/issues/{key}/results", class: returnsVersionText | parsesStoredVersion, handler: "(*server).listCheckResults"},
	{route: "GET /api/v1/issues/{key}/role-holders", class: noVersion, handler: "(*server).getIssueRoleHolders"},
	{route: "GET /api/v1/issues/{key}/steps", class: noVersion, handler: "(*server).listIssueSteps"},
	{route: "GET /api/v1/issues/{key}/subscribers", class: noVersion, handler: "(*server).listIssueSubscribers"},
	// Reads max(v.number) via summaryLatestVersion.
	{route: "GET /api/v1/issues/{key}/summary", class: versionMetadata, handler: "(*server).getIssueSummary"},
	// readLenses calls refs.Node -> resolveNodes (v.authors, v.created_at), refs.PinnedParent (max(v.number)) and, for a pinned block, refs.BlockTextAt (the version's existence; block text from document_block_texts, not returned) and RemovedBlockNode (v.authors, v.created_at).
	{route: "GET /api/v1/lenses", class: versionMetadata, handler: "(*server).listLenses"},
	{route: "GET /api/v1/limits", class: noVersion, handler: "(*server).getLimits"},
	{route: "GET /api/v1/machine-logins", class: noVersion, handler: "(*server).listMachineLogins"},
	{route: "GET /api/v1/me/agent-tokens", class: noVersion, handler: "(*server).listAgentTokens"},
	{route: "GET /api/v1/me/agents/state", class: noVersion, handler: "(*server).getUserAgentState"},
	// readMyAgreements reads answer_agreements, asks, events, agent_tokens and the ask's graph_tuples (asks.NodeAnswerColumn); no artifact or version.
	{route: "GET /api/v1/me/agreements", class: noVersion, handler: "(*server).listMyAgreements"},
	{route: "GET /api/v1/me/answers", class: noVersion, handler: "(*server).listMyAnswers"},
	// Calls loadArtifact (discards artifact.Versions) and reads user_document_reads.
	{route: "GET /api/v1/me/documents/{id}/read", class: versionMetadata, handler: "(*server).getDocumentRead"},
	{route: "GET /api/v1/me/replies", class: noVersion, handler: "(*server).listMyReplies"},
	{route: "GET /api/v1/me/reviews", class: noVersion, handler: "(*server).listMyReviews"},
	{route: "GET /api/v1/me/state", class: noVersion, handler: "(*server).getUserState"},
	// getMergeWindowTail reads the merge window's queue facts alone (delivery.ReadWindowTail), no artifact or version.
	{route: "GET /api/v1/merge-window/repos/{owner}/{name}/tail", class: noVersion, handler: "(*server).getMergeWindowTail"},
	{route: "GET /api/v1/messages/{id}", class: noVersion, handler: "(*server).getMessageThread"},
	{route: "GET /api/v1/messages/{id}/blocks", class: noVersion, handler: "(*server).getMessageBlocks"},
	{route: "GET /api/v1/messages/{id}/history", class: noVersion, handler: "(*server).getMessageHistory"},
	{route: "GET /api/v1/near-copy-checks", class: noVersion, handler: "(*server).getNearCopyChecks"},
	{route: "GET /api/v1/near-copy-checks/{id}", class: noVersion, handler: "(*server).getNearCopyCheck"},
	{route: "GET /api/v1/people", class: noVersion, handler: "(*server).listPeople"},
	{route: "GET /api/v1/people/{login}/nodes", class: noVersion, handler: "(*server).listPersonNodes"},
	{route: "GET /api/v1/priorities", class: noVersion, handler: "(*server).listPriorities"},
	{route: "GET /api/v1/priorities/{id}/history", class: noVersion, handler: "(*server).priorityHistory"},
	{route: "GET /api/v1/projects", class: noVersion, handler: "(*server).listProjects"},
	{route: "GET /api/v1/projects/{key}/architecture", class: noVersion, handler: "(*server).getArchitectureTree"},
	{route: "GET /api/v1/projects/{key}/architecture-source", class: noVersion, handler: "(*server).getArchitectureSource"},
	{route: "GET /api/v1/projects/{key}/architecture-sources", class: noVersion, handler: "(*server).listProjectArchitectureSources"},
	{route: "GET /api/v1/projects/{key}/artifacts", class: returnsVersionText, handler: "(*server).listProjectArtifacts"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}", class: returnsVersionText, handler: "(*server).getArtifact"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactBlocks"},
	// Reads max(v.number) via summaryLatestVersion.
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/summary", class: versionMetadata, handler: "(*server).getProjectDocumentSummary"},
	// Refuses as_of (asOfNoHistory), so VersionAskedText is unreachable; reaches storedText, versionOfText and storedAskedText.
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/text", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactText"},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getArtifactVersion"},
	{route: "GET /api/v1/projects/{key}/plans", class: noVersion, handler: "(*server).listProjectPlans"},
	{route: "GET /api/v1/projects/{key}/related", class: returnsVersionText, handler: "(*server).getRelated"},
	{route: "GET /api/v1/projects/{key}/results", class: noVersion, handler: "(*server).listSpecCheckResults"},
	// listProjectSpecSources reads spec_sources and projects alone (no artifact or version).
	{route: "GET /api/v1/projects/{key}/spec-sources", class: noVersion, handler: "(*server).listProjectSpecSources"},
	{route: "GET /api/v1/reference-targets", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferenceTargets"},
	{route: "GET /api/v1/references", class: returnsVersionText | parsesStoredVersion, handler: "(*server).getReferences"},
	{route: "GET /api/v1/references/questions", class: returnsVersionText, handler: "(*server).getReferenceQuestions"},
	{route: "GET /api/v1/related-checks", class: noVersion, handler: "(*server).getRelatedChecks"},
	{route: "GET /api/v1/schema/blocks", class: noVersion, handler: "(*server).getBlockSchema"},
	{route: "GET /api/v1/search", class: returnsVersionText, handler: "(*server).search"},
	{route: "GET /api/v1/search/coverage", class: noVersion, handler: "(*server).searchCoverage"},
	{route: "GET /api/v1/search/results", class: returnsVersionText, handler: "(*server).search"},
	{route: "GET /api/v1/settings/architecture-sources", class: noVersion, handler: "(*server).listArchitectureSources"},
	{route: "GET /api/v1/settings/new-issue", class: noVersion, handler: "(*server).getNewIssueSettings"},
	{route: "GET /api/v1/settings/project-default-assignees", class: noVersion, handler: "(*server).listProjectDefaultAssignees"},
	{route: "GET /api/v1/signins", class: noVersion, handler: "(*server).listSignIns"},
	{route: "GET /api/v1/users", class: noVersion, handler: "(*server).listUsers"},
	{route: "GET /api/v1/whoami", class: noVersion, handler: "(*server).whoami"},
})
