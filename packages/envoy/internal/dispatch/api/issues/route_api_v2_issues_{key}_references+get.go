package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/references", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/references"),
		Description: "An issue's references, one hop in each direction, in one list or more. The issue's own content " +
			"is its documents and their blocks, its asks and their parts, and its comments and messages and their " +
			"blocks; a link is a mention, or a typed pointer while GET /api/v2/references lists it. relation names " +
			"the lists, with commas between them: links, the nodes the issue's own content links to; linked_from, the nodes that link to the " +
			"issue or to its own content; or members (the default), the documents the issue's own content links to. " +
			"A member's node is the document, or, where a link names the address of a document the pre-mortem " +
			"conversion retired, the lens that address moved to, while the reader may see that lens; the member's " +
			"artifact is then the retired document, which links lists as its issue, or as itself once it is deleted. " +
			"mentions_out and mentions_in are the mentions of " +
			"GET /api/v2/issues/{key}/reference-summary, each way: a node that a link of another kind joins to the issue in " +
			"either direction is in neither, a node linked both ways is a row of mentions_out alone, with also_references " +
			"true, and the order is by the node's newest link in either direction, newest first. Each list has one row for each node, " +
			"a block or a part counted as its document or item; the issue and its own content are in no list, nor is a node that only a " +
			"structural edge joins to the issue, such as its parent or a child. " +
			"A caller that sent Dispatch-Trees: 1 is also " +
			"given name_tree on each row: its name as the tree a reader is shown. artifact is a document's row on links and " +
			"members, and null on every other row. Each other list is in the order of the node's " +
			"kind, then its id. A read of several lists holds them one after the other, members before links before linked_from " +
			"whatever the order in which relation names them, and relation on each row is the list that the row is of. " +
			"A mention list is read alone: relation that names one beside another list is 400 INVALID_QUERY, before the issue is read. " +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}, total the " +
			"rows of the lists together. A node the caller may not read, of any kind, answers as one that no node holds: it is no " +
			"row of any list and counts in no total, and as the parent or the issue_key that a row's node names, it is " +
			"withheld: the parent is null and the issue_key is left out. The answer carries an ETag over the page it answers, its relations and its rows " +
			"whole; If-None-Match answers 304. The statements of the reference read " +
			"share one 2 s budget, and a read that reaches it reads nothing and answers 503 " +
			"REFERENCES_TIMEOUT, to be asked again later; the issue's existence check and the read of each listed " +
			"document's row run outside it. 404 " +
			"ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueReferencesV2,
		Resource: "references", Kind: core.KindCollectionForAPI,
		Query: issueReferencesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[referenceRowV2]{}},
		Refusals: core.ListRefusals(core.IssueMissingRefusal, apicode.Refusal{Condition: apicode.ReferenceListsConflict, Code: apicode.InvalidQuery},
			apicode.Refusal{Condition: apicode.ReferencesBudgetSpent, Code: apicode.ReferencesTimeout}),
		RefusalForm: core.RefusalProblem,
	}
})
