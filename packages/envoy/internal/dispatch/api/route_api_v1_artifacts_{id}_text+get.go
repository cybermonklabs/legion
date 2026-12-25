package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/text",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "A document's canonical markdown, its whole-document token, its version, unsettled and its asks. " +
		"version is the newest version whose stored markdown is that markdown, and " + unsettledText + ". " +
		"A reader that reads asks sends Dispatch-Asks: 1 and is served markdown with no server-owned attribute on any ask block " +
		"(state, answered_by, answered_at, selected, answer, invalid, copied_from, copied_from_document), whatever the live document " +
		"or its stored versions hold, so the text uploads back unchanged; a request without that header is served the form kept " +
		"for one release for the readers of the release before, with selected, answer and invalid taken off every ask block " +
		"and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them. " +
		"Both forms answer the same token and the same asks, and a version's own text (GET /api/v1/artifacts/{id}/versions/{number}) " +
		"keeps the stored bytes. asks answers each ask block of the markdown in document order, read from the ask that answers " +
		"for it, under the names those attributes carried: {block_id, state?, answered_by?, answered_at?, selected?, answer?, copied_from?, copied_from_document?}. " +
		"state is the ask's, a copy's source's (copied_from naming the source ask and copied_from_document its document's dispatch:// address), " +
		"resolved for a block of a closed issue's document no settlement has indexed, and absent for any other block no ask indexes yet, " +
		"a question nobody has opened; who answered, when, the options chosen and the words stand on an answered ask alone. " +
		"A document with no ask block answers no asks member, as the release before answered every document.\n\n" +
		"delete_count is the number of times Dispatch marked the document deleted, or 0 if it never did. Dispatch reads the count after the text. " +
		"A restore does not reset it. The dashboard sends this count when it opens the document WebSocket. " +
		"A stale count closes a socket that supports document deletion with 4410. " +
		"An earlier page's upgrade answers 409 if the document has been marked deleted at least once, even after restore. " +
		"A marked document answers 404 on the socket upgrade for pages that support document deletion. " +
		"document_delete is true when marked deletion and restore are enabled for the document's project. It does not report the caller's permissions. " +
		"Every successful text response includes document_delete, but older servers can omit it. Neither field is included in the /api/v2 rows that include the text. " +
		"With ?update_range=true the live response includes update_range: {first, last}, the lowest and highest stored document update versions as decimal strings. " +
		"It is omitted when there are no stored updates, document_delete is false, or the request reads at a historical cut. " +
		"With ?blocks=true the answer carries the document's blocks as well, each as GET /api/v1/artifacts/{id}/blocks reports it, " +
		"rendered from the one tree the markdown and the token come from, so their byte ranges index the markdown served: " +
		"a listing read this way cannot be split by another session's write." +
		"\n\n" +
		"A marked document gives 410 ARTIFACT_DELETED. A stored tree outside the Proof schema gives 409 DOC_SCHEMA " +
		"with the document's delete_count, which the upload that repairs it names. An unknown element gives 409 DOC_NEWER_CONTENT. " +
		"An unloadable durable history gives 409 DOCUMENT_UNLOADABLE. A document Dispatch does not hold, including one that was " +
		"permanently removed, gives 404 ARTIFACT_TEXT_NOT_FOUND, which keeps a page's saved edits of it.",
	Handler:   (*server).getArtifactTextByID,
	Successor: deletedFor(http.MethodGet, "/artifacts/{id}?include=text"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactTextNotFound, NotFoundMessage: textNotFoundMessage},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route answers the markdown and the document token of the document's newest version at the cut, in the form the request reads with or without Dispatch-Asks: 1, its asks with each ask's state and answer as the ask's newest event at the cut gives them, and with ?blocks=true the blocks of that version. " + asOfTypelessVersionAtACut, WriteNote: docsCompactionNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactTextWithUpdateRange{}, Params: artifactTextAsOfQuery{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: outsideSchemaText{}}},
	},
	VariesOnAsks: true,
})
