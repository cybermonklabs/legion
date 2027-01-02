package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/references", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistoryNoted("Writes nothing itself. With an after position, readReferences waits on the event horizon; the observation may persist event_horizon through writePersisted on its own context, as with since on /api/v1. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (DocsCompactionNote)."),
		Description: "Edges of one node in the reference graph: to=<dispatch ref> its backlinks or from=<dispatch ref> its " +
			"links, exactly one (400 INVALID_REFERENCE); kind=<kind>,<kind>... keeps those edge kinds, and a kind this build " +
			"does not emit is listed in unknown_kinds beside the page rather than refused. Some edges have two names, and " +
			"kind takes either: needs for a blocked_by between issues and a depends_on between components, part_of for a " +
			"child_of and for a document's attached_to, and replies_to for an answers between two comments. Each edge comes once, under the " +
			"name kind holds: under the older one (blocked_by, depends_on, child_of, attached_to) where kind holds both, " +
			"and under the newer one where kind is absent. A reply has one edge, replies_to, to the comment or the ask that it " +
			"replies to directly, or to the block or part of it that the reply names, where the caller gets that block. Where kind " +
			"holds answers without replies_to, the edge between two comments comes as answers, and a reply to an ask does not come. " +
			"dependency_kind=build or runtime " +
			"keeps the edges of that kind between components alone, under either name, and each of them answers its " +
			"kind as dependency_kind. within=true with to=<issue> reads the edges that end at the issue or at a document, an ask, a comment " +
			"or a message of it, or at a block of one, and at names the node such an edge ends at, left out where it ends at the issue itself. " +
			"An edge that ends at a retired document of the issue names the issue there. " +
			"It takes kind=prevented_by,part_of or one of the two, where part_of is the place of a lens or a constraint and not that of a " +
			"block, a document or a child issue; no kind, another kind, dependency_kind, from, or a to that is no issue is 400 INVALID_REFERENCE. " +
			"With no kind, an ask's backlinks " +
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
			"of the edges the filters keep. 404 NOT_FOUND for a node nothing holds, 410 ARTIFACT_DELETED for a document deleted, 409 ID_AMBIGUOUS for a short id two items " +
			"carry; an after above the highest event id written, or an after or a before that is no integer of 0 or more, is " +
			"400 POSITION_INVALID naming the parameter and source_seq. The edges can cross projects, and a node the " +
			"caller may not read, of any kind, answers as a node nothing holds: read as the node, it is 404 NOT_FOUND, in the " +
			"same words; as an edge's other end, or as the block an edge is at, its edge is in no page and counts in no " +
			"total; as the parent or the issue_key that a node the caller may read names, it is withheld: the parent is null and the issue_key is left out. A restricted member gets 403 RESTRICTED_MEMBER. " + referenceBlockIndexOwedDescription(),
		Handler:  (&Server{Server: s}).listReferencesV2,
		Resource: "references", Kind: routing.KindLog, Position: sourceSeqPosition,
		Query: referencesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: referencesV2{}},
		Refusals: core.ListRefusals(core.PositionRefusal, referenceInvalidRefusal,
			apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal, core.DocumentServiceDownRefusal),
	}
})
