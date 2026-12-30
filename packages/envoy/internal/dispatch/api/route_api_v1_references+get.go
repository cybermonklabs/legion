package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/references",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightUntilPrivateForAPI,
	Description: "Edges of one node in the reference graph: ?to=<dispatch ref> backlinks or ?from= links; ?kind=, ?since=<events.id> (mentions only, read up to the event log's safe horizon: every mention committed before the read, unless an open transaction holds the horizon back past 1 s, when the read answers the mentions at or below it and a later read the rest). A caller with no cursor starts from since=0, which lists every mention committed before the read that carries a source_seq, and after that reads again from the highest source_seq an answer showed it. source_seq is the mention's publication position. A mention written with no event (a rebuild, a backfill, an older build) carries no source_seq until a later write of its source stamps it with that write's event, and until then only a read without since lists it. A late block index publishes every unlisted mention at the references.published event its own transaction appends; already published mentions keep their positions. A signed-in page may start from GET /auth/whoami's event_head instead, which takes a cookie, a trusted header or a bearer that holds the person scope, so any other bearer caller starts from 0. Never take a since from max(events.id) read straight from the database: event ids are not commit order, and an id taken that way can stand above an edge that commits later. An empty answer is not proof that nothing is new, so the caller reads again with the id it holds. A ?to= reference whose item id or block id is written short (8 characters or more, never a whole uuid) names the one item of the owner the reference names that carries it: the issue of dispatch://<KEY>/ask/<prefix>, the document of a #b-<prefix>; the node answered carries the whole id, a prefix two of them carry is 409 ID_AMBIGUOUS listing both, and one nothing carries is the 404 the reference as written always gave. A whole id is read whatever owner the reference names, as it always was. " + referenceBlockIndexOwedDescription() +
		" The graph can return edges across projects, and answers a node the caller may not read, of any " +
		"kind, as one that no node holds. Read as the node, it is the 404 of a missing node, in the same " +
		"words. As an edge's other end, or as the block an edge is at, its edge is left out. As the parent " +
		"or the issue_key that a node the caller may read names, it is withheld: the parent is null and the issue_key is left out. A restricted member gets 403 RESTRICTED_MEMBER. " +
		"A direct message, a message whose thread root is on no issue, whatever issue key its reference spells, is a node the caller " +
		"may read only as GET /api/v1/messages/{id} reads its thread: a caller that holds the person scope, or one " +
		"that names in ?session= the session the thread was sent to, a session that wrote a reply in it, or a " +
		"session the Envoy listener says replaced that recipient; a session the message reached reads it only " +
		"once it has replied. To any other caller an edge to it is left out, as above. Read as the node, by to " +
		"or from naming it or a block of it, it is refused as that route refuses it, with none of its node or " +
		"text: 400 SESSION_REQUIRED when no session is named, 403 THREAD_FORBIDDEN for a session outside the " +
		"thread, 403 ACTOR_SESSION_MISMATCH when the named session belongs to another person, and 503 " +
		"ENVOY_UNAVAILABLE when the listener cannot say who replaced the recipient (an edge to it is then left " +
		"out). A short id names only messages the caller may read: a prefix that only such direct " +
		"messages carry answers as one nothing carries, and a 409 ID_AMBIGUOUS lists none of them. " +
		messagePrefixBoundDescription +
		"It returns the newest edges first. Supply exactly one " +
		"of to for backlinks or from for outgoing links. Dispatch parses the reference without applying the " +
		"text index length limit. kind accepts a comma-separated list of structural edge kinds and block[] " +
		"attribute names. A kind this build does not emit returns no edges and appears in unknown_kinds. " +
		"since returns only mentions whose event ID is greater than the supplied ID. The response contains " +
		"node and edges. Each edge contains the other node and can carry excerpt, created_at and source_seq. " +
		"view=node gives the same node with an empty edges list, without reading the edges. A repeated or invalid view is 400 INVALID_QUERY. " +
		"For a document backlink, excerpt comes from the block that contains the mention. The queried node, " +
		"each edge node and each edge block expose made_by, made_at, changed_by, changed_at, parent and " +
		"parent_version where available, and always state (live, gone, proposed, settled or overtaken) and " +
		"visibility (project, or author for a node its author alone reads), live and project for a node the " +
		"node and tuple store holds no row of. The graph lists document mentions from their blocks. The block node " +
		"names its document in document. A block[] pointer is an edge of the attribute kind. Dispatch lists " +
		"it only while the target has an allowed type. Mentions from a comment block, an issue message block " +
		"or an ask part come from a node of kind block. Its ID has the form comment/<uuid>#<block id>, " +
		"message/<uuid>#<block id> or ask/<uuid>#<part id>. parent names the comment, message or ask. Reading " +
		"a document, comment, message or ask includes edges at its blocks or parts, with the source or target " +
		"block in block. Include part_of in kind to see membership edges. A reply to a block or part appears " +
		"once, under that block or part. A #b-<id> reference returns a block node with its full current text. " +
		"A pin #b-<id>@v<N> selects a document version, a comment revision or an ask part revision. pin " +
		"contains version, ref, text and state (unchanged, changed or removed). A removed pin has " +
		"removed_version and returns no edges. A ?to= address of a document whose moved_to reaches a lens " +
		"that stands - the pre-mortem conversion moves the address of the document it retires to the lens " +
		"it writes in its place - names that lens as node, and the edges listed beside it are the " +
		"document's citations; a lens the caller may not see leaves the address answering as it would " +
		"with no move. An invalid reference returns 400 INVALID_REFERENCE. A message " +
		"block cannot have a version pin and returns the same error if it has one. An invalid since returns " +
		"400 INVALID_SINCE. Dispatch returns 404 for a missing node, an unpinned block that does not exist " +
		"now or a document block ID longer than " + strconv.Itoa(text.MaxBlockIDBytes) + " UTF-8 bytes. An absent or unindexed document version, a " +
		"revision past the current revision, or a pin that did not contain the block also returns 404. The " +
		"error calls an ask block a part. " +
		"?dependency_kind=build or runtime selects the depends_on edges of that kind alone; " +
		"any other value returns 400 INVALID_QUERY. Each depends_on edge between components " +
		"answers its kind as dependency_kind.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getReferences(arg0, arg1)
	},
	Successor:             core.SuccessorIs(http.MethodGet, "/references"),
	Read:                  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI, WriteNote: "Writes nothing itself. With ?since=, the read waits on the event horizon, as the event log does, and may start the horizon's observation, which runs on a goroutine of its own and writes event_horizon on a context of its own (writePersisted), at most once a second, after the readers that joined the observation have their answer and before the reader that started it has its own: the server's write for every reader alike. Without ?since= it does not read the horizon. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (docsCompactionNote)."},
	Shape:                 core.RouteShape{Status: http.StatusOK, Response: core.GraphReferencesRead{}, Params: referencesQuery{}},
	ResolvesQueryIDPrefix: true,
})
