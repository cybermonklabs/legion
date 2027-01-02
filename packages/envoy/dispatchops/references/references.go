// Package references declares the read of Dispatch's reference graph: the links of one node, in one
// direction. Package graph of internal/dispatch/api holds its handler (ReferenceOperations).
package references

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("references", routing.Policy{})

// SourceSeq is the member of an edge that after and before compare.
const SourceSeq = "source_seq"

// newest is the order of the edges by when each was made: its kind, its other end, the block and the place
// that it stands at, and the kind of a dependency tell two of one time apart.
var newest = []keyset.Column{
	{Type: keyset.Time, Descending: true},
	{Type: keyset.Text},
	{Type: keyset.Text},
	{Type: keyset.Text},
	{Type: keyset.Text, Empty: keyset.EmptyLast},
	{Type: keyset.Text},
}

// Paged is the paging of the edges in each order that sort names. Edges of one source_seq stand newest first in
// both directions.
//
// An order by source_seq is fixed but for one change: an edge without one can get it, and then moves from the end
// of the list to its place. after and before leave such an edge out. Without them a reader that is past that
// place misses it, which the description says.
var Paged = map[routing.QuerySort]resource.Paging{
	{Field: "created_at"}:                   resource.PagedBy(byCreation().Reversed()),
	{Field: "created_at", Descending: true}: resource.PagedBy(byCreation()),
	{Field: SourceSeq}:                      resource.PagedBy(bySourceSeq(false)),
	{Field: SourceSeq, Descending: true}:    resource.PagedBy(bySourceSeq(true)),
}

func byCreation() keyset.Order {
	return keyset.Order{Name: "created_at", Fixed: true, Columns: newest}
}

func bySourceSeq(descending bool) keyset.Order {
	first := keyset.Column{Type: keyset.Integer, Descending: descending, Empty: keyset.EmptyAlwaysLast}
	return keyset.Order{Name: SourceSeq, Fixed: true, Columns: append([]keyset.Column{first}, newest...)}
}

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/references",
		Description: "Edges of one node in the reference graph: to=<dispatch ref> its backlinks or from=<dispatch ref> its links, " +
			"exactly one (400 INVALID_REFERENCE); kind=<kind>,<kind>... keeps those edge kinds, and a kind this build " +
			"does not emit is listed in unknown_kinds beside the page rather than refused. Some edges have two names, and " +
			"kind takes either: needs for a blocked_by between issues and a depends_on between components, part_of for a " +
			"child_of and for a document's attached_to, and replies_to for a comment's answers. Each edge comes once, " +
			"under the name kind holds, and under the older one (blocked_by, depends_on, child_of, attached_to, answers) " +
			"where kind holds both or is absent; a reply to the first comment of a thread comes as replies_to there, not " +
			"as answers. dependency_kind=build or runtime keeps the depends_on edges of that kind alone, under either " +
			"name, and each of them between components answers its kind as dependency_kind. within=true with to=<issue> " +
			"reads the edges that end at the issue or at a document, an ask, a comment or a message of it, or at a block " +
			"of one, and at names the node such an edge ends at, left out where it ends at the issue itself. An edge that " +
			"ends at a retired document of the issue names the issue there. It takes kind=prevented_by,part_of or one of " +
			"the two, where part_of is the place of a lens or a constraint and not that of a block, a document or a child " +
			"issue; no kind, another kind, dependency_kind, from, or a to that is no issue is 400 INVALID_REFERENCE. With " +
			"no kind, an ask's backlinks leave out its own replies and parts, and a document's, an ask's, a comment's or " +
			"a message's leave out part_of. Position: source_seq, the mention's publication position in events.id. A late " +
			"block index publishes an unlisted mention at the references.published event its own transaction appends; " +
			"published mentions keep their positions. after=<source_seq> keeps the mentions above it, structural edges " +
			"carrying none, read up to the event log's safe horizon: the mentions committed before the read, unless an " +
			"open transaction holds the horizon back past 1 s, when the read answers the mentions at or below it and a " +
			"later read the rest; a reader that starts from after=0 reads on from the highest source_seq it was shown. " +
			"before=<source_seq> keeps the mentions below it. sort=-created_at (the default, newest first), created_at, " +
			"source_seq or -source_seq, and with no sort an after reads up source_seq and a before alone down it. limit 0 " +
			"to 200 (default 50), and offset or the page_token that next holds: next is the address of the next page, " +
			"null on the last one and with limit=0. An edge with no source_seq stands last in an order by it, and can get " +
			"one between two pages: with neither after nor before, a reader can then miss that edge. total the exact " +
			"count of the edges the filters keep. 404 NOT_FOUND for a node nothing holds, 410 ARTIFACT_DELETED for a " +
			"document deleted, 409 ID_AMBIGUOUS for a short id two items carry; an after above the highest event id " +
			"written, or an after or a before that is no integer of 0 or more, is 400 POSITION_INVALID naming the " +
			"parameter and source_seq. The edges can cross projects, and a node the caller may not read, of any kind, " +
			"answers as a node nothing holds: read as the node, it is 404 NOT_FOUND, in the same words; as an edge's " +
			"other end, or as the block an edge is at, its edge is in no page and counts in no total; as the parent or " +
			"the issue_key that a node the caller may read names, it is withheld: the parent is null and the issue_key is " +
			"left out. A restricted member gets 403 RESTRICTED_MEMBER. An unpinned reference to a block of a document " +
			"whose block index is owed - its newest version is not indexed - is 409 BLOCK_INDEX_OWED with Retry-After: " +
			"90, naming the document and that version, but for a decision or a reading whose node the store holds, not " +
			"gone, and the caller may see, which answers that node: a write that leaves its blocks to be indexed later " +
			"states one for each decision and reading its version holds. A block the caller may not see, of a document " +
			"the caller may see, is that 409, as a block the document does not hold is, and once the document is indexed " +
			"both answer as a block nobody holds. A decision or a reading the owed version does not hold is that 409 as " +
			"well, though its node stands: a write that runs no typed-node pass, an older build's among them, leaves the " +
			"nodes an earlier version stated. A decision or a reading that answers carries its text as the owed version " +
			"holds it and the last change the index records for it when it indexes that version, but for one whose text " +
			"only another renderer version's respelling moved, whose last change answers the owed version while the index " +
			"is owed. Such a decision or reading that a moved_to reaches answers the same.",
	},
	Policy: routing.Policy{
		Resource: "references",
		Kind:     routing.KindLog,
		Position: routing.PositionField{Field: SourceSeq, Type: routing.PositionInteger},
		List:     resource.Bounds,
		Orders:   []keyset.Order{byCreation(), bySourceSeq(false)},
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Versions: routing.OnlyV2,
		Read: routing.Read{
			Writes: routing.ReadWritesNothing,
			AsOf:   routing.AsOfNoHistory,
			WriteNote: "Writes nothing itself. With an after position, readReferences waits on the event horizon; the " +
				"observation may persist event_horizon through writePersisted on its own context, as with since on " +
				"/api/v1. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that " +
				"calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of " +
				"which write different prefixes, or whose placement in that text passed the request's budget of placement " +
				"work, is read through the document service, whose cold read may queue a compaction (DocsCompactionNote).",
		},
		Refusals: slices.Concat(resource.ListRefusals, resource.Paging{}.Refusals(), []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
			{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid},
			{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
		}),
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
	Offset         int                      `query:"offset" minimum:"0" default:"0"`
	To             string                   `query:"to" allowEmptyValue:"true"`
	Within         bool                     `query:"within"`
	From           string                   `query:"from" allowEmptyValue:"true"`
	Kind           []string                 `query:"kind" allowEmptyValue:"true"`
	DependencyKind string                   `query:"dependency_kind" enum:"build,runtime"`
	After          routing.Optional[string] `query:"after" allowEmptyValue:"true"`
	Before         routing.Optional[string] `query:"before" allowEmptyValue:"true"`
	Sort           string                   `query:"sort" enum:"created_at,-created_at,source_seq,-source_seq" default:"-created_at"`
}

type ListAnswer struct{ Body ReferencesV2 }

type ReferencesV2 struct {
	Node                               displaymodel.GraphNodeRead `json:"node"`
	UnknownKinds                       []string                   `json:"unknown_kinds,omitempty"`
	dispatchwire.Page[ReferenceEdgeV2] `dispatch:"private"`
	Next                               *string `json:"next" doc:"The address of the next page, to be sent as it stands. It is null on the last page and with limit=0."`
}

type ReferenceEdgeV2 struct {
	displaymodel.GraphEdgeRead `dispatch:"private"`
	At                         *model.GraphNode `json:"at,omitempty"`
}
