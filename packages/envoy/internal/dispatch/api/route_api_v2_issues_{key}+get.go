package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "Read one issue: its own fields, and artifacts, its documents, files and images in " +
			"creation order as GET /api/v2/issues/{key}/artifacts lists them. exclude=artifacts leaves artifacts " +
			"out: the answer is then the issue's own fields and the members include= names, read with no " +
			"statement on the issue's documents. It carries " + issuePriorityFields +
			". include= adds, each as a member of its " +
			"name: blocks, the keys of the issues whose blocked_by names it, sorted, [] when none; " +
			"comment_count, how many comments GET /api/v2/issues/{key}/comments lists with no " +
			"artifact=, 0 when it holds none; progress, its spec's task-list items and its direct " +
			"children, each null when it has none; open_asks, its open asks, oldest first, each as GET " +
			"/api/v2/asks answers it; children, its direct children, each with a rollup of its subtree; design_gates, the " +
			"document each design-gate step records and whether the deployment's gate holds the issue's tree on it, null " +
			"where the daemon said " +
			"nothing, in step order; reach, where its route reaches now and what state the session holding its " +
			"claim is in, read from the Envoy listener, each null where there is none; where the listener did not " +
			"answer, a route's route_status is unknown with route_status_reason unreachable or refilling, a session " +
			"holder's holder_state is unknown, and route_holder, last_seen and takeable_at are null; " +
			"referenced_by_count, how many references to it stand; pull_request, the issue's selected pull request " +
			"as {repo, number, state, url}, null where it has none, chosen from the pull requests Dispatch credits to " +
			"it from every attribution source: an open one first, then a merged one, the merge into its repository's " +
			"default branch that it made itself before any other, then a closed one, the newest merge and then the " +
			"higher number first within each; pull_request_heads, each of those pull requests whose head commit, 40 " +
			"or 64 lower-case hex digits, and head branch Dispatch holds, as {repo, number, state, head_sha, " +
			"head_ref}, by repository and number, [] when none; and legion, " +
			"its Legion state from what the Legion intake recorded of the daemon of its project, the body a " +
			"/ws/live legion_issue view of it carries. In legion, configured is whether that project names a Legion " +
			"daemon, state is null where the daemon does not record the issue, waiting_on in the shape GET " +
			"/api/v1/issues/{key}/legion answers it, read is the newest read of the daemon " +
			"or null where none was recorded, and runs_revision counts the tuples of its runs, 0 with no " +
			"run, and grows with each write of a run that stores something new. A project that names no daemon is not " +
			"refused: its issue answers configured false, state null and read null. 404 ISSUE_NOT_FOUND for an issue " +
			"that does not exist. include=blocker_evidence adds the facts needed to check when a code dependency merged. " +
			"It includes the issue's creation time and each move out of done through the returned last_seq. " +
			"It lists generation starts in generation order, using the earlier of Dispatch's first observation " +
			"of that generation and its first step start. It lists every plan version, " +
			"started merge steps with pull requests, and current dependents with their link times. " +
			"It lists every attributed pull request in any state and each linked GitHub pull request, even without a cached head. " +
			"Each list is empty when it has no entries." +
			" A plan task's needs is null if the plan did not record its dependencies." +
			childStartWaitText +
			" With exclude=artifacts and no include, the response has the issue fields from PATCH " +
			"/api/v1/issues/{key}, without artifacts or write advice. With exclude=artifacts and no includes, the " +
			"handler batches two statements in one round trip: the issue row and its external links. A cancelled issue " +
			"includes cancelled_close_seq from its latest close event. This read does not query documents, versions, asks, " +
			"comments or children. If Dispatch-Trees: 1 is set " +
			"and the components attachment has mode none, the response also has the stored reason tree in " +
			"components_reason_tree. The Legion daemon uses exclude=artifacts for its IssueRow read. This route " +
			"does not read at a past cut. A read-only token that carries a cut receives 403 " +
			contracts.DispatchAsOfTokenNotServed + ". This route rejects undeclared query keys with 400 QUERY_KEY_UNKNOWN " +
			"before any issue lookup. A server that predates exclude names that key in the refusal.",
		Handler:  s.getIssueV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Query:    issueReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueReadV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal},
	}
})
