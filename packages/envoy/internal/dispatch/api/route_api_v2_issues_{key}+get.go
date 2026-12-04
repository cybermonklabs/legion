package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}", Auth: authAny, Versions: onlyV2,
		// The includes read issue facts, reach, design gates and sampled Legion state.
		Read: answersAtACut(readNoHistory, "At a cut the route reads the issue from its newest state event at or before the cut, "+
			"with the documents that existed then. include=open_asks and include=children give the asks and the children "+
			"that existed then, and include=progress counts in tasks the task items of the primary document's newest version at the cut. "+
			"The pull request, the design gates and the references to the issue keep no history, so pull_request, include=design_gates and include=referenced_by_count "+
			"leave their member out, and the route roster keeps no past state, so include=reach leaves out the route's reach of an issue "+
			"with a route and the holder's liveness of an issue a session holds. An issue made after the cut is 404 ISSUE_NOT_FOUND.",
			"include=legion"),
		Description: "Read one issue: its own fields, pull_request where one is attributed to it, and artifacts, its documents, files and images in " +
			"creation order as GET /api/v2/issues/{key}/artifacts lists them. exclude=artifacts leaves artifacts " +
			"and pull_request out: the answer is then the issue's own fields and the members include= names, read with no " +
			"statement on the issue's documents or its pull request. It carries " + issuePriorityFields +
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
			"referenced_by_count, how many references to it stand; and legion, " +
			"its Legion state from what the Legion intake recorded of the daemon of its project, the body a " +
			"/ws/live legion_issue view of it carries. In legion, configured is whether that project names a Legion " +
			"daemon, state is null where the daemon does not record the issue, waiting_on in the shape GET " +
			"/api/v1/issues/{key}/legion answers it, read is the newest read of the daemon " +
			"or null where none was recorded, and runs_revision counts the tuples of its runs, 0 with no " +
			"run, and grows with each write of a run that stores something new. A project that names no daemon is not " +
			"refused: its issue answers configured false, state null and read null. 404 ISSUE_NOT_FOUND for an issue " +
			"that does not exist.",
		Handler:  s.getIssueV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Query:    issueReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueReadV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal},
	}
})
