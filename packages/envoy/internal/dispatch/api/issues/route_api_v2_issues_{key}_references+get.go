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
		Description: "An issue's references, one hop in each direction, one list at a time. The issue's own content " +
			"is its documents and their blocks, its asks and their parts, and its comments and messages and their " +
			"blocks; a link is a mention, or a typed pointer while GET /api/v2/references lists it. relation names " +
			"the list: links, the nodes the issue's own content links to; linked_from, the nodes that link to the " +
			"issue or to its own content; linked_from_only, the rows of linked_from whose node is in no row of links; or " +
			"members (the default), one row for each document that a link names. Where a " +
			"pre-mortem's conversion moved that document's address to a lens, the row's node is the lens and its artifact " +
			"is the retired document, whose versions stay readable. The other lists have one row for each node, a " +
			"block or a part counted as " +
			"its document or item; the issue and its own content are in no list, nor is a node that only a " +
			"structural edge joins to the issue, such as its parent or a child. " +
			"also_references on each row is true where the links go both ways: the issue's own content links to the node, " +
			"and the node links to the issue or to its own content. It is false on every row of linked_from_only. " +
			"A caller that sent Dispatch-Trees: 1 is also " +
			"given name_tree on each row: its name as the tree a reader is shown. Each list is in the order of the node's " +
			"kind, then its id. limit 1 to 200 (default 50) and offset; {items, total, limit, offset}, total the " +
			"rows of the list. A node the caller may not read, of any kind, answers as one that no node holds: it is no " +
			"row of any list and counts in no total, and as the parent or the issue_key that a row's node names, it is " +
			"withheld: the parent is null and the issue_key is left out. The answer carries an ETag over the page it answers, its relation and its rows " +
			"whole; If-None-Match answers 304. The statements of the reference read " +
			"share one 2 s budget, and a read that reaches it reads nothing and answers 503 " +
			"REFERENCES_TIMEOUT, to be asked again later; the issue's existence check and the read of each listed " +
			"document's row run outside it. 404 " +
			"ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listIssueReferencesV2,
		Resource: "references", Kind: core.KindCollectionForAPI,
		Query:       issueReferencesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[referenceRowV2]{}},
		Refusals:    core.ListRefusals(core.IssueMissingRefusal, apicode.Refusal{Condition: apicode.ReferencesBudgetSpent, Code: apicode.ReferencesTimeout}),
		RefusalForm: core.RefusalProblem,
	}
})
