package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/merge-window/rules",
	Auth:    authAny,
	Description: "The merge window's rules observation of each repository DISPATCH_MERGE_WINDOW_REPOS names, sorted: {repositories: [{repo, window_trunk, observation, coverage}]}, repositories [] where it names none. " +
		"observation is the repository's stored row, null before any was written: {repo, trunk, known, unread, required_check, integration_id, observed_at, writer_app_id, writer_revision, writer_seen_at}. " +
		"The reconcile writes the rules half at each read of the trunk's rules: the ref read, whether the read answered (unread names what it met where it did not), whether a rule requires the merge-window check there, the App it binds it to, and the read's time. " +
		"The window's evaluator writes the writer half at each pass: the App it posts the check as, its build's commit (\"\" for an unstamped build), and the pass's time. " +
		"window_trunk is refs/heads/ and the default branch the window's last complete read recorded, \"\" before one; coverage is {enforced, reason}, the judgement a merge_after write of the repository is held to at the server's clock, reason one of unread, wrong_trunk, not_required, wrong_app, no_writer or stale, \"\" where enforced. " +
		"It reads PostgreSQL alone.",
	Handler: (*server).getMergeWindowRules,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: mergeWindowRulesAnswer{}},
})
