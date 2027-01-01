package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/nodes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: "For a caller that sent " +
			"Dispatch-Trees: 1, the document of each listed node's excerpt that is cut from a document's block and calls a footnote is " +
			"read through the document service, for the definitions the excerpt's tree reads its calls with. " + core.DocsCompactionNote},
		Description: "The nodes under the issue at the node state ?state= names that the caller may see: each {node, " +
			"excerpt}, node the graph node as every read answers it (kind, id, ref, state, visibility and the rest) and " +
			"excerpt the words an edge at it shows, null where it has none. state is required and takes proposed alone; no " +
			"state, and any other, is 400 INVALID_QUERY. A node under the issue is the issue itself, a document of the issue " +
			"or one of its blocks, an ask, a comment or a message of the issue or one of their blocks, and a lens, a finding, " +
			"a risk or a constraint standing under one of those, in the order of their kind and their id. A node the caller " +
			"may not see is in no list and total does not count it: one reserved for another author, and one on a recorded " +
			"result the caller may not read, among them. Dispatch-Trees: 1 adds text_tree in each excerpt. With no limit, " +
			"reads the whole list; limit (1 or more) and offset select a page. Answers {items, total, limit, offset}. An " +
			"issue that does not exist, and one the caller may not see, are the same 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueNodesV2,
		Resource: "nodes", Kind: routing.KindCollection,
		Query: issueNodesV2Query{}, List: routing.ListBounds{Whole: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[proposedNode]{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.NodeListStateUnnamed, Code: apicode.InvalidQuery}),
		RefusalForm: routing.RefusalProblem,
	}
})
