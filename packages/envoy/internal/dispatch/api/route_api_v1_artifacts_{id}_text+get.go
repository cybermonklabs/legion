package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/text",
	Auth:    authAny,
	Description: "A document's canonical markdown, its whole-document token, its version, unsettled and its asks. version is the newest version whose stored markdown is that markdown, and " + unsettledText + ". A reader that reads asks sends Dispatch-Asks: 1 and is served markdown with no server-owned attribute on any ask block (state, answered_by, answered_at, selected, answer, invalid, copied_from, copied_from_document), whatever the live document or its stored versions hold, so the text uploads back unchanged; a request without that header is served the form kept for one release for the readers of the release before, with selected, answer and invalid taken off every ask block and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them. Both forms answer the same token and the same asks, and a version's own text (GET /api/v1/artifacts/{id}/versions/{number}) keeps the stored bytes. asks answers each ask block of the markdown in document order, read from the ask that answers for it, under the names those attributes carried: {block_id, state?, answered_by?, answered_at?, selected?, answer?, copied_from?, copied_from_document?}. state is the ask's, a copy's source's (copied_from naming the source ask and copied_from_document its document's dispatch:// address), resolved for a block of a closed issue's document no settlement has indexed, and absent for any other block no ask indexes yet, a question nobody has opened; who answered, when, the options chosen and the words stand on an answered ask alone. A document with no ask block answers no asks member, as the release before answered every document. " + markdownTreeText + " With ?blocks=true the answer carries the document's blocks as well, each as GET /api/v1/artifacts/{id}/blocks reports it, rendered from the one tree the markdown and the token come from, so their byte ranges index the markdown served: a listing read this way cannot be split by another session's write." +
		"\n\n" +
		"The current markdown_tree is CurrentTextTree, also served by the issue and project text routes and " +
		"/api/v2 document reads with include=text. Each top-level node that can be paired with one live block " +
		"of the same type carries that block's attrs.blockId. Pairing uses both trees' ranges in the same " +
		"markdown, never equal text (pmdoc.StampTopLevelBlockIDs). A repeated id, a missing id, a block drawn " +
		"as several nodes or a node whose range or type cannot be paired gets no id. " +
		"Anchor marks (proofComment, proofSuggestion, dispatchAsk) are added only with Dispatch-Marks: 1 " +
		"beside Dispatch-Trees: 1, and each of these routes varies on both headers. A build before " +
		"Dispatch-Marks does not read that header and serves no anchor mark, which a page reads as none. " +
		"Marks cover their own characters, including in table cells, only when their row is readable " +
		"(currentTextField.stamp). They carry id, by, any createdAt, a comment's resolved, and a suggestion's " +
		"kind, status and pending insert or replacement content. Only marks still in the current tree are " +
		"served: a resolved comment keeps its mark, but accepting or rejecting a suggestion removes its " +
		"live mark. Unproved mark segments are left off and logged. Block identity and character pairing " +
		"are independent, so a node without a block id can still carry a mark. Neither the text-keyed " +
		"cache nor its stored rows hold these additions. A read at a past cut, a pinned version and a read " +
		"without the header keep their existing shapes. If history cannot load and the stored version " +
		"must be rendered again to strip ask attributes, the read serves only ids its markdown writes and " +
		"no anchor mark, and logs that it cannot prove them (storedAskedText). No id minted by that " +
		"read-back parse is served. An id-only settlement repair changes no text token, so it sends no " +
		"document-view frame." +
		"\n\n" +
		"A stored tree outside the Proof schema gives 409 DOC_SCHEMA. An unknown element gives 409 " +
		"DOC_NEWER_CONTENT. An unloadable durable history gives 409 DOCUMENT_UNLOADABLE.",
	Handler:   (*server).getArtifactText,
	Successor: deletedFor(http.MethodGet, "/artifacts/{id}?include=text"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route answers the markdown and the document token of the document's newest version at the cut, in the form the request reads with or without Dispatch-Asks: 1, its asks with each ask's state and answer as the ask's newest event at the cut gives them, and with ?blocks=true the blocks of that version. " + asOfTypelessVersionAtACut, WriteNote: docsCompactionNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactText{}, Params: artifactTextAsOfQuery{},
	},
})
