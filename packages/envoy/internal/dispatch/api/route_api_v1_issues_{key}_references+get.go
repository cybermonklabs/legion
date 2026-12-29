package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/references",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "An issue's references, one hop in each direction: {links, linked_from, members, truncated}, under an ETag (If-None-Match answers 304). The issue's own content is its documents and their blocks, its asks and their parts, and its comments and messages and their blocks; a link is a mention, or a typed pointer while GET /api/v1/references lists it. links is every node the issue's own content links to, and linked_from every node that links to the issue or to its own content, one row for each node, a block or a part counted as its document or item; the issue and its own content are in neither, nor is a node that only a structural edge joins to the issue, such as its parent or a child. Each row is {node, name, kinds, via}: the node as GET /api/v1/references names it, the words shown for it, the distinct kinds of its links in order, and the lowest of the issue's nodes at the near end; each list is in the order of the node's kind, then its id, and is [] when it has no row." +
		" A node the caller may not read, of any kind, answers as one that no node holds: it is no row of " +
		"either list and no member, and as the parent or the issue_key that a row's node names, it is " +
		"withheld: the parent is null and the issue_key is left out." +
		" A caller that sent Dispatch-Trees: 1 is also given name_tree on each row: its name as the tree a reader is shown. members is the documents of links, each {artifact, kind, address, depth, via} with the document's versions and its row's via, and truncated says whether the read was cut: depth is always 1 and truncated always false, since the read reads one hop, and both stay for the clients that read them. A member's kind and address are artifact and the document's address, or, where a link names the address of a document the pre-mortem conversion retired, lens and the address of the lens the document's moved_to reaches, while the reader may see that lens; the member's artifact is then the retired document, which links lists as its issue. A link to a block of that document names no address of the document, so it makes no lens member. ?versions=latest leaves each member's artifact.versions holding only its latest version, under its own ETag; absent, empty or all is the full answer; another value, or versions given more than once, is 400 INVALID_QUERY. Every statement of the reference read (the links out, the links in and the names of their nodes) shares one 2 s budget, and a read that reaches it reads nothing and answers 503 REFERENCES_TIMEOUT, to be asked again later; the issue's existence check and the read of each member's document run outside it." +
		" The read counts a document block as its document while the current version contains it. It counts a " +
		"current ask part, comment block, or message block as its owning item. The ETag changes when either " +
		"list changes, such as after a new " +
		"link or an edit to a linked node's displayed data, and when a member's address moves, as a " +
		"conversion of its document into a lens moves it. counts=only answers the two disclosure totals without rows. direction=out or in answers one disclosure in its display order, limit 1 to 200 (default 50) and offset (default 0). A link in both directions appears only in out, with also_references true." +
		" A node is deliberate when either directional row has a kind other than mentions, and is in the class mentions otherwise. A node in both directions keeps the outgoing row's kinds." +
		" With direction, kind_class=deliberate or mentions keeps the rows of that class, and order=newest orders the rows by the newest created_at of each node's links, newest first, then by node kind and id; the page then also answers kind_class and order as given, and its total is the rows of the class after in drops each node that is in out." +
		" form=summary, alone or beside versions, reads one closure and answers {form, out, in}: each way's deliberate rows whole in the display order, and its mentions as a page of the 50 newest, newest first, with their total; it holds no member." +
		" form other than summary, form beside counts, direction, limit, offset, kind_class or order, kind_class or order without direction, and a kind_class or order of another value or given twice answer 400 INVALID_QUERY.",
	Handler:   (*server).getIssueReferences,
	Successor: successorIs(http.MethodGet, "/issues/{key}/references"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: issueReferencesRead{}, Params: issueReferencesQuery{},
		Also: []routeAnswer{
			{Status: http.StatusOK, Body: issueReferenceCounts{}},
			{Status: http.StatusOK, Body: referenceDisclosureClassPage{}},
			{Status: http.StatusOK, Body: referenceDisclosureSummary{}},
			{Status: http.StatusNotModified},
		},
	},
})
