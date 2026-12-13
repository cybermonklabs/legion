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
			"The design gates and the references to the issue keep no history, so include=design_gates and include=referenced_by_count "+
			"leave their member out, and the route roster keeps no past state, so include=reach leaves out the route's reach of an issue "+
			"with a route and the holder's liveness of an issue a session holds. An issue made after the cut is 404 ISSUE_NOT_FOUND.",
			"include=legion"),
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
			"referenced_by_count, how many references to it stand; and legion, " +
			"its Legion state from what the Legion intake recorded of the daemon of its project, the body a " +
			"/ws/live legion_issue view of it carries. In legion, configured is whether that project names a Legion " +
			"daemon, state is null where the daemon does not record the issue. state carries phase, phase_since, phase_start_seen, roles, slot, waiting_line, blocked_by and waiting_on. " +
			"phase_since is when Dispatch stored the phase, and phase_start_seen is false for the first phase it recorded. " +
			"roles lists {role, state} for each role with a claim, or []. slot is its slot index or null. " +
			"waiting_line is {place, length}, with place starting at 1, or null if the issue is absent from that line. " +
			"blocked_by lists blockers in the daemon's order, or []. In awaiting_children these are the daemon's open child issues, not blocker links. " +
			"waiting_on is {kind, ask, artifact_id, gate_version, since, answered_at, answered_by}. " +
			"All but kind are omitted when the daemon supplied none, and no other member is included. " +
			"It is null without a wait, or when the stored object cannot decode or names no kind. Invalid objects log the issue key. " +
			"read is the newest read of the daemon " +
			"or null where none was recorded, and runs_revision counts the tuples of its runs, 0 with no " +
			"run, and grows with each write of a run that stores something new. A project that names no daemon is not " +
			"refused: its issue answers configured false, state null and read null. 404 ISSUE_NOT_FOUND for an issue " +
			"that does not exist." +
			" With exclude=artifacts and no include, the response has the issue fields from PATCH " +
			"/api/v2/issues/{key}, without artifacts or write advice. With exclude=artifacts and no includes, the " +
			"handler batches two statements in one round trip: the issue row and its external links. This read " +
			"does not query documents, versions, asks, comments, events or children. If Dispatch-Trees: 1 is set " +
			"and the components attachment has mode none, the response also has the stored reason tree in " +
			"components_reason_tree. The Legion daemon uses exclude=artifacts for its IssueRow read. " +
			"At a cut the slim read answers the historical issue row too, or 404 ISSUE_NOT_FOUND if the issue " +
			"was made after the cut; include=legion is refused 400 AS_OF_NOT_SERVED. Undeclared query keys " +
			"are refused 400 QUERY_KEY_UNKNOWN when named once or 400 INVALID_QUERY when named more than once, " +
			"before any issue lookup. A server that predates exclude names that key in the refusal.",
		Handler:  s.getIssueV2,
		Resource: "issues", Kind: kindItem, Key: "{key}",
		Query:    issueReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: issueReadV2{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal},
	}
})
