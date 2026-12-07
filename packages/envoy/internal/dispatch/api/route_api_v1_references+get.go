package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/references",
	Auth:        authAny,
	Description: "Edges of one node in the reference graph: ?to=<dispatch ref> backlinks or ?from= links; ?kind=, ?since=<events.id> (mentions only, read up to the event log's safe horizon: every mention committed before the read, unless an open transaction holds the horizon back past 1 s, when the read answers the mentions at or below it and a later read the rest). A caller with no cursor starts from since=0, which lists every mention committed before the read that carries a source_seq, and after that reads again from the highest source_seq an answer showed it. A mention written with no event (a rebuild, a backfill, an older build) carries no source_seq until a later write of its source stamps it with that write's event, and until then only a read without since lists it. A signed-in page may start from GET /auth/whoami's event_head instead, which takes a cookie or a trusted header and not a bearer, so a bearer caller starts from 0. Never take a since from max(events.id) read straight from the database: event ids are not commit order, and an id taken that way can stand above an edge that commits later. An empty answer is not proof that nothing is new, so the caller reads again with the id it holds. A ?to= reference whose item id or block id is written short (8 characters or more, never a whole uuid) names the one item of the owner the reference names that carries it: the issue of dispatch://<KEY>/ask/<prefix>, the document of a #b-<prefix>; the node answered carries the whole id, a prefix two of them carry is 409 ID_AMBIGUOUS listing both, and one nothing carries is the 404 the reference as written always gave. A whole id is read whatever owner the reference names, as it always was. An unpinned reference to a block of a document whose block index is owed - a version the block-index reconciliation has not indexed yet - is 409 BLOCK_INDEX_OWED with Retry-After: 30, naming the document and that version, but for a decision or a reading, whose node the write that accepted the version stated and which answers as it will once indexed, but for a block whose text only another renderer version's respelling moved, whose last change answers the owed version until the reconciliation runs.",
	Handler:     (*server).getReferences,
	Successor:   successorIs(http.MethodGet, "/references"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: "Writes nothing itself. With ?since=, the read waits on the event horizon, as the event log does, and the horizon's observation, which may run on this request's goroutine, writes event_horizon on a context of its own (writePersisted), at most once a second, after its waiters have their answer: the server's write for every reader alike. Without ?since= it does not read the horizon. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	// The references read answers graphReferencesRead, whose node carries its text's tree and
	// whose pin carries the pinned text's, so the route names that read for the reason
	// GET /api/v1/projects/{key}/architecture names its own.
	Shape: routeShape{Status: http.StatusOK, Response: graphReferencesRead{}, Params: referencesQuery{}},
})
