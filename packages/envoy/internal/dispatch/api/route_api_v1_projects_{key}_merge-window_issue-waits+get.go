package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/merge-window/issue-waits",
	Auth:    authAny,
	Description: "Each open issue of the project that holds a merge_after link or a merge-window receipt, sorted by key, with its merge waits as the merge window last posted them: {project, issues: [{issue, state, unknown, repo, head_sha, check_run_id, receipt_seq, posted_at, waits, inherited_rank}]}, issues [] where none. " +
		"state is current only for a receipt at the head of the issue's open pull request that judged the merge order the issue holds now; otherwise it is unknown, with unknown no_receipt, no_head, stale_head or stale_relation, waits [] and inherited_rank null, since an unread receipt is no empty wait. " +
		"waits is [{predecessor, reason}], reason order_pending, order_unknown, separate_entry, unenforceable or queued_alias; inherited_rank is null or {ranks, lent_by}. " +
		"It reads PostgreSQL alone. 404 PROJECT_NOT_FOUND for a project that does not exist, and for a private project a credential naming another project may not see.",
	Handler: (*server).getMergeWindowIssueWaits,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: mergeWindowIssueWaits{}},
})
