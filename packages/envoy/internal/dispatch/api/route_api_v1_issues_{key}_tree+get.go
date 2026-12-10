package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/tree",
	Auth:    authAny,
	Description: fmt.Sprintf("One issue's tree as the caller may see it, read from the issue's own sources - its row, the blocks of its documents, its asks, its decisions and their readings, its comments and its messages - while its documents have not moved to the node store: "+
		"{issue, converted, documents, nodes, document_nodes, tuples, cursor, remaining, comments_before}. converted is false and documents names the issue's spec, Verification document and plan by artifact id, each null where the issue holds none; the issue's own node carries both again. "+
		"nodes is the issue's own node, then each node before its children: under the issue its memo first (the callout its spec opens with), then under each node its asks, comments and messages by when each was made, then its typed blocks by their document - the spec, the Verification document, the plan, then the other documents - and their position in it. "+
		"The tree holds every typed block of the issue's role documents, the decision, reading and ask blocks the Decisions read names in its other documents, every question and approval ask at any state but gone, and admitted conversation prose. A comment or message is admitted when a person wrote it or wrote in its thread. A message by the Legion daemon and every message under a daemon root are excluded. The tree holds no untyped role-document block, workflow record (plan, step run, status move or claim) or block of a comment or message, and a document only as context. "+
		"An otherwise unvoiced comment thread on returned typed text is retained as context, including its replies. "+
		"A typed block stands under the nearest typed block of its document that holds it, else under the issue; a comment under the comment its request answered (answers), else the comment its reply_to names, else the ask its ask_id names, else its document, else the issue; a message under the message its in_reply_to names, else the issue. "+
		"A reply's replies_to_block is answered as its pointer, replies_to_block {kind, id}, the block of its parent it names, never as its parent, and is absent where the reader may not see that block or its item, or the block is gone; every other read keeps the shared loaders' parents. "+
		"A parent the reader may not see, or that no source holds now, is replaced by the nearest node above it the reader may see, and nothing of it is answered, its words inside a visible block's text included. A parent the read holds no tree node of - the issue on a later comment page, a document, a comment of another comment page - is answered as a context node (role context), and the node stands under the issue in the walk. A context node names no parent and imports no context. Each context node stands, with its own tuples, on the first page that names it: as a node's parent, at a node's tuple's far end, or at the far end of the tuple of a context that page answers. "+
		"Each node: kind and id as the store keys it (a block's `<ref_key>#<block id>`), block_id, supertag, role, parent {kind, id, supertag, first_line}, replies_to_block on a reply that names a block, author, state, visibility, made_at, edited_at, deleted_at and deleted_by on a comment or a message that holds them, attributes, text and, for a caller that sent Dispatch-Trees: 1, text_tree; document {artifact_id, slug, position} on a node of a document; ask {options, urgency, multiple, answer_state, answer, selected, answered_by, answered_at, declined} on a question, no decision payload on an approval ask; converted and documents on the issue. placement_seq is the current part_of tuple's seq for an indexed document block and is absent on legacy sources that store none. tuples is every current stored relation between two returned nodes, of every kind, with store identities at both ends. "+
		"rank is the current stored rank value, null where none is stated; legacy document order comes from the parser. "+
		"document_nodes is each other document of kind doc the issue lists, {artifact_id, slug, block_count}, block_count the number of blocks GET /api/v1/artifacts/{id}/blocks lists for it, on the first page alone. "+
		"The comment page is the %[1]d newest comments older than ?comments_before=<made_at>,<id> (made_at in RFC 3339, UTC, with microseconds), or the %[1]d newest without it, by made_at and then by id; comments_before is the position of the oldest comment of the page where older ones remain, and null where none does. A read with comments_before answers the comments of that page alone, with their context. "+
		"A page holds at most %[2]d nodes, context included, and at most %[3]d bytes of JSON, its tuples, its context and the newline after it included. A page that ends early answers cursor, which ?cursor= reads on from beside the same comments_before, and remaining: every walk node after the page, including all later refused nodes, plus every context the full continuation actually delivers, never 0; both are null on the last page. "+
		"A node that cannot stand on a page of its own within %[3]d bytes is refused 413 TREE_NODE_TOO_LARGE, {code, error, node: {kind, id}, encoded_bytes, bound, cursor}; a node that, with the context nodes it brings, holds more than the page's node bound is refused 413 TREE_NODE_CONTEXT_TOO_LARGE, {code, error, node: {kind, id}, node_count, bound, cursor}, bound the node bound in force. Each refusal's cursor is the page after the node, null where none follows, and owes the context a later page answers; a page that holds nodes ends before such a node and its cursor names it. Nothing is shortened: the node's document reads answer it whole. "+
		"A cursor of another shape, of another reader, or beside another comments_before, and one that names no node of the read, are 400 INVALID_QUERY naming cursor; a comments_before of another shape is 400 INVALID_QUERY naming comments_before; a key that names no issue is 404 NOT_FOUND. "+
		"The cursor binds its issue and visible legacy-source contents and order; if those sources changed, read the first page again after 400 INVALID_QUERY.",
		contracts.TreeCommentPageSize, contracts.TreePageMaxNodes, contracts.TreePageMaxBytes),
	Handler: (*server).getIssueTree,
	Read:    readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: "Reads existing issue, artifact, conversation, decision and tuple readers, then documents' blocks through the document service (docs.Service.TextWithBlocks, docs.Service.Blocks). " + docsCompactionNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: displaymodel.IssueTreeRead{}, Params: issueTreeQuery{},
		Refusals: []routeAnswer{
			{Status: http.StatusRequestEntityTooLarge, Body: issueTreeNodeTooLarge{}},
			{Status: http.StatusRequestEntityTooLarge, Body: issueTreeNodeContextTooLarge{}},
		},
	},
})
