package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/reference-rows", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Read:  core.ReadNoHistoryNoted("Writes nothing itself. For a caller that sent Dispatch-Trees: 1, the document of each excerpt of the page that is cut from a document's block and calls a footnote, where that document is one of the first 16 such documents of the issue's whole list, is read through the document service, whose cold read may queue a compaction (DocsCompactionNote)."),
		Description: "One page of an issue's Referenced by list as one surface of the dashboard draws it. to=dispatch://<KEY> names " +
			"the issue, and any other target is 400 INVALID_REFERENCE; surface=header lists every edge the page draws and " +
			"surface=details also leaves out each edge whose citing item (its node, or the ask, comment or message a block of one " +
			"belongs to) is an ask, a comment or a message of the issue itself; kind=<kind>,<kind>... names the edge kinds and " +
			"node_kind=<kind>,<kind>... the citing node kinds the page draws, each required (400 INVALID_QUERY), and a member " +
			"named again counts once; kind takes either name of an edge that has two, as GET /api/v2/references does, and the " +
			"row holds the name asked for; a member that is no edge kind GET /api/v1/references reads, or no node kind the graph " +
			"resolves, names no row, and an edge of any other kind is no row. The list is the edges of " +
			"GET /api/v1/references?to=<the issue> the surface draws, less " +
			"each edge whose source belongs to a project or a conversation the caller may not read, or that is a person, a " +
			"session or a role the caller may not read, or a page of such a role or session, grouped by source (the " +
			"citing node's document, else the ask, comment or message a block of one belongs to, else the node), each source in " +
			"the place of its newest edge and its edges in that read's order, newest first; each row is the edge as that read " +
			"answers it, with each excerpt's text_tree for a caller that sent Dispatch-Trees: 1, carrying the footnotes of the " +
			"same 16 documents that read gives them, less a document the caller may not read. limit 1 to 200 (default 20) and " +
			"offset index that list; {items, total, limit, offset}, and total is null: GET /api/v2/reference-row-count counts " +
			"the list. Beside the page, node is the issue as GET /api/v2/references answers it, sources each source the page " +
			"holds rows of, in the order of its first row, as {key, nodes, rows}: nodes and rows count the distinct citing " +
			"nodes and the rows of that whole source in the list, on earlier pages, on the page and after it. more says " +
			"whether the list holds a row after the page. 404 NOT_FOUND for an issue that does not exist, the caller may " +
			"not see, or of a project the caller may not read.",
		Handler:  (&Server{Server: s}).listReferenceRowsV2,
		Resource: "reference-rows", Kind: routing.KindCollection,
		Query: referencedByRowsV2Query{},
		List:  referencedByRowsList,
		Shape: core.RouteShape{Status: http.StatusOK, Response: referencedByRowsV2{}},
		Refusals: core.ListRefusals(referenceInvalidRefusal, referencedByIncompleteRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound}, core.DocumentServiceDownRefusal),
	}
})
