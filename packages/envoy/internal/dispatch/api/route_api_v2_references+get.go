package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/references", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  core.ReadNoHistoryNoted("Writes nothing itself. With an after position, readReferences waits on the event horizon; the observation may persist event_horizon through writePersisted on its own context, as with since on /api/v1. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (docsCompactionNote)."),
		Description: "Edges of one node in the reference graph: to=<dispatch ref> its backlinks or from=<dispatch ref> its " +
			"links, exactly one (400 INVALID_REFERENCE); kind=<kind>,<kind>... keeps those edge kinds, and a kind this build " +
			"does not emit is listed in unknown_kinds beside the page rather than refused. dependency_kind=build or runtime " +
			"keeps the depends_on edges of that kind alone, and each depends_on edge between components answers its kind as " +
			"dependency_kind. With no kind, an ask's backlinks " +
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
			"400 POSITION_INVALID naming the parameter and source_seq. The edges can cross projects, and a node the " +
			"caller may not read, of any kind, answers as a node nothing holds: read as the node, it is 404 NOT_FOUND, in the " +
			"same words; as an edge's other end, or as the block an edge is at, its edge is in no page and counts in no " +
			"total; as the parent or the issue_key that a node the caller may read names, it is withheld: the parent is null and the issue_key is left out. A restricted member gets 403 RESTRICTED_MEMBER. " +
			"A direct message, a message whose thread root is on no issue, whatever issue key its reference spells, is a node the caller may " +
			"read only as GET /api/v1/messages/{id} reads its thread: a caller that holds the person scope, or one that " +
			"names in session= the session the thread was sent to, a session that wrote a reply in it, or a session the " +
			"Envoy listener says replaced that recipient; a session the message reached reads it only once it has " +
			"replied. To any other caller an edge to it is in no page and counts in no total, as above. Read as the " +
			"node, by to or from naming it or a block of it, it is refused as that route refuses it, with none of its " +
			"node or text: 400 SESSION_REQUIRED when no session is named, 403 THREAD_FORBIDDEN for a session outside " +
			"the thread, 403 ACTOR_SESSION_MISMATCH when the named session belongs to another person, and 503 " +
			"ENVOY_UNAVAILABLE when the listener cannot say who replaced the recipient (an edge to it is then left " +
			"out). A short id names only messages the caller may read: a prefix that only such direct " +
			"messages carry answers as one nothing carries, and a 409 ID_AMBIGUOUS lists none of them. " +
			messagePrefixBoundDescription +
			referenceBlockIndexOwedDescription(),
		Handler:  (&server{Server: s}).listReferencesV2,
		Resource: "references", Kind: core.KindLogForAPI, Position: sourceSeqPosition,
		Query: referencesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: referencesV2{}},
		Refusals: core.ListRefusals(core.PositionRefusal, referenceInvalidRefusal,
			apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			core.RefPrefixAmbiguousRefusal, messagePrefixBoundRefusal,
			directThreadNoSessionRefusal, directThreadOutsideRefusal, core.ActingSessionMismatchRefusal, core.EnvoyUnreachableRefusal),
	}
})
