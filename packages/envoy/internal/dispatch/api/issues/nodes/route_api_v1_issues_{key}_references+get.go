package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/references",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, OnRequestPool: true,
	OwnerRules: []store.OwnerRule{store.OwnerReadsDeclaredTargets},
	Description: "An issue's references, one hop in each direction: {links, linked_from, members, truncated}, under an ETag (If-None-Match answers 304). The issue's own content is its documents and their blocks, its asks and their parts, and its comments and messages and their blocks; a link is a mention, or a typed pointer while GET /api/v1/references lists it. links is every node the issue's own content links to, and linked_from every node that links to the issue or to its own content, one row for each node, a block or a part counted as its document or item; the issue and its own content are in neither, nor is a node that only a structural edge joins to the issue, such as its parent or a child. Each row is {node, name, kinds, via}: the node as GET /api/v1/references names it, the words shown for it, the distinct kinds of its links in order, and the lowest of the issue's nodes at the near end; each list is in the order of the node's kind, then its id, and is [] when it has no row." +
		" A node the caller may not read, of any kind, answers as one that no node holds: it is no row of " +
		"either list and no member, and as the parent or the issue_key that a row's node names, it is " +
		"withheld: the parent is null and the issue_key is left out." +
		" A caller that sent Dispatch-Trees: 1 is also given name_tree on each row: its name as the tree a reader is shown. members is the documents of links, each {artifact, kind, address, depth, via} with the document's versions and its row's via, and truncated says whether the read was cut: depth is always 1 and truncated always false, since the read reads one hop, and both stay for the clients that read them. A member's kind and address are artifact and the document's address, or, where a link names the address of a document the pre-mortem conversion retired, lens and the address of the lens the document's moved_to reaches, while the reader may see that lens; the member's artifact is then the retired document, which links lists as its issue. A link to a block of that document names no address of the document, so it makes no lens member. ?versions=latest leaves each member's artifact.versions holding only its latest version, under its own ETag; absent, empty or all is the full answer; another value, or versions given more than once, is 400 INVALID_QUERY. Every statement of the reference read (the links out, the links in and the names of their nodes) shares one 2 s budget, and a read that reaches it reads nothing and answers 503 REFERENCES_TIMEOUT, to be asked again later; the issue's existence check and the read of each member's document run outside it." +
		" The read counts a document block as its document while the current version contains it. It counts a " +
		"current ask part, comment block, or message block as its owning item. The ETag changes when either " +
		"list changes, such as after a new " +
		"link or an edit to a linked node's displayed data, and when a member's address moves, as a " +
		"conversion of its document into a lens moves it. counts=only answers the two disclosure totals without rows. direction=out or in answers one disclosure in its display order, limit 1 to 200 (default 50) and offset (default 0). A link in both directions appears only in out, with also_references true.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getIssueReferences(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/references"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: IssueReferencesRead{}, Params: issueReferencesQuery{},
		Also: []routing.StatusBody{
			{Status: http.StatusOK, Body: issueReferenceCounts{}},
			{Status: http.StatusOK, Body: core.Page[referenceDisclosureRow]{}},
			{Status: http.StatusNotModified},
		},
	},
})
