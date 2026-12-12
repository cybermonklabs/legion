package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/references", Auth: authAny, Versions: onlyV2,
		Read: readNoHistoryNoted("Writes nothing itself. With an after position, readReferences waits on the event horizon; the observation may persist event_horizon through writePersisted on its own context, as with since on /api/v1. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (docsCompactionNote)."),
		Description: "Edges of one node in the reference graph: to=<dispatch ref> its backlinks or from=<dispatch ref> its " +
			"links, exactly one (400 INVALID_REFERENCE); kind=<kind>,<kind>... keeps those edge kinds, and a kind this build " +
			"does not emit is listed in unknown_kinds beside the page rather than refused. With no kind, an ask's backlinks " +
			"leave out its own replies and parts, and a document's, an ask's, a comment's or a message's leave out part_of. " +
			"Position: source_seq, the mention's publication position in events.id. A late block index publishes an unlisted " +
			"mention at the references.published event its own transaction appends; published mentions keep their positions. " +
			"after=<source_seq> keeps the mentions above " +
			"it, structural edges carrying none, read up to the event log's safe horizon: the mentions committed before the " +
			"read, unless an open transaction holds the horizon back past 1 s, when the read answers the mentions at or below " +
			"it and a later read the rest; a reader that starts from after=0 reads on from the highest source_seq it was " +
			"shown. before=<source_seq> keeps the mentions below it. sort=-created_at (the default, newest first), " +
			"created_at, source_seq or -source_seq, and with no sort an after reads up source_seq and a before alone down it. " +
			"limit 1 to 200 (default 50) and offset; total the exact count " +
			"of the edges the filters keep. 404 NOT_FOUND for a node nothing holds, 409 ID_AMBIGUOUS for a short id two items " +
			"carry; an after above the highest event id written, or an after or a before that is no integer of 0 or more, is " +
			"400 POSITION_INVALID naming the parameter and source_seq. " + referenceBlockIndexOwedDescription() +
			" The graph can return edges across projects and parses references without the text index's length limit. " +
			"kind accepts structural edge kinds and block[] attribute names. Each item names the other node and " +
			"may carry excerpt, created_at and source_seq. A document backlink's excerpt is from the block " +
			"containing the mention. The queried node, each edge node and each edge block expose made_by, made_at, " +
			"changed_by, changed_at, parent and parent_version where available. They always expose state " +
			"(live, gone, proposed, settled or overtaken) and visibility (project or author). A node with no stored " +
			"row defaults to live and project. Document mentions come from blocks whose document names their " +
			"document. A block[] attribute edge is listed only while its target has an allowed type. " +
			"Comment blocks, message blocks and ask parts are block nodes with IDs comment/<uuid>#<block id>, " +
			"message/<uuid>#<block id> and ask/<uuid>#<part id>. Their parent names the containing item. " +
			"Reading a document, comment, message or ask includes edges at its blocks or parts, with that block " +
			"in block. Include part_of in kind for membership edges. A reply to a block or part appears once, " +
			"under that block or part. #b-<id> returns a block with its full current text. #b-<id>@v<N> pins a " +
			"document version, comment revision or ask part revision. pin carries version, ref, text and state " +
			"(unchanged, changed or removed). A removed pin also carries removed_version and returns no edges. " +
			"A message block cannot have a version pin: 400 INVALID_REFERENCE. A missing node or current block " +
			"is 404 NOT_FOUND, as is an absent or unindexed document version, a revision past the current revision, " +
			"or a pin that did not contain the block. " +
			routeDescriptionNumbers.Sprintf("A document block id over %d UTF-8 bytes is also 404 NOT_FOUND. ", text.MaxBlockIDBytes) +
			"An ask block is called a part in the refusal. A short item or block id in to, at least eight " +
			"characters, resolves within the owner the reference names and returns its whole id. A whole id " +
			"is read regardless of the written owner. A converted document's to address names its standing " +
			"moved_to lens as node, with the document's citations beside it. A lens hidden from the caller " +
			"leaves the address behaving as if it had not moved. A mention written without an event has no " +
			"source_seq until a later source write stamps it. Only a read without after or before lists it " +
			"before then. Never obtain an after from max(events.id): event IDs are not commit order. " +
			"A bearer starts at after=0. A cookie or trusted-header caller can instead use GET /auth/whoami's " +
			"event_head. An empty page does not prove nothing is new: retain the last source_seq and read again.",
		Handler:  s.listReferencesV2,
		Resource: "references", Kind: kindLog, Position: sourceSeqPosition,
		Query: referencesV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: referencesV2{}},
		Refusals: listRefusals(positionRefusal, referenceInvalidRefusal,
			apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			refPrefixAmbiguousRefusal),
	}
})
