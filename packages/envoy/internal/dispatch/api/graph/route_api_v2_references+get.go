package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	served := &Server{Server: s}
	document := referencesV2Entry("/artifacts/{id}/linked-things", routing.SightPath, referencesV2Query{}, served.listReferencesV2)
	document.IDs = documentkit.V2DocumentIDs()
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/references", Versions: routing.OnlyV2,
		Description: "What links to a thing, or what a thing links to. to=<dispatch ref> lists the things that link to it, and " +
			"from=<dispatch ref> those that it links to. Each item is one thing: a document, an ask, a comment or a message with all the " +
			"links that its blocks and parts hold, or another node. The item holds the thing as node, the name that it goes by, and its " +
			"links, newest first. A link holds its kind, the node at its other end (a block names the document or the item that it " +
			"belongs to as its parent), the words there as excerpt, created_at, and source_seq, the event that announced a mention; a " +
			"depends_on link between components holds its dependency_kind. at is the part of the thing asked about where the link is: " +
			"with to= the block that is linked to, with from= the block that holds the link, and absent where the link is at the thing " +
			"itself. to and from in the answer are the things asked about, null where the request names none. " +
			"from=<document> with to=<document> lists the links from the blocks of the first to the blocks of the second: one item, the " +
			"first document, whose links each hold the block that links as node, the block that it links to as at, and created_version, " +
			"the version that the link came with. " +
			"kind=<kind>,<kind>... keeps those kinds of links, and exclude_kinds=<kind>,<kind>... all others; both together are 400 " +
			"INVALID_INPUT, and so is a kind that there is none of, with the kinds that there are. Some links have two names, and both " +
			"keys take either: needs for a blocked_by between issues and a depends_on between components, part_of for a child_of and " +
			"for a document's attached_to, and replies_to for a comment's answers. Each link comes once, under the name that kind " +
			"holds, and under the older one where kind holds both or is absent. With neither, an ask's own replies " +
			"and parts are left out of what links to it, and so is part_of for a document, an ask, a comment or a message. " +
			"dependency_kind=build or runtime keeps the depends_on links of that kind alone. exclude_own=true, for to=<issue> alone, " +
			"leaves out the asks, the comments and the messages of the issue itself. within=true, for to=<issue> with " +
			"kind=prevented_by,part_of or one of the two, lists the lenses, the constraints and the risks that such a link joins to the " +
			"issue, or to a document, an ask, a comment or a message of it or a block of one; at is then the node that the link ends " +
			"at, absent where it ends at the issue itself. It takes no dependency_kind. sort=-made_at, the default, goes by when " +
			"the thing of an item was made, newest first, with the things that have no such time last; sort=made_at is that order " +
			"backwards. It never changes, so each thing that links from the first page to the last comes once. sort=-cited_at goes " +
			"by the newest link of an item, newest first, so an item moves when a new link joins it. limit is 1 to 5000 items (default " +
			"50), and a page also ends before the item that would take it past 5000 links; an item that has more alone is a page of " +
			"its own. next is the address of the next page, null on the last one. total is null, and limit=0 answers it with no item. " +
			"All links and nodes of an answer are of one moment. A missing thing is 404 with the code of its kind, such as " +
			"ISSUE_NOT_FOUND, and a thing that the caller may not see answers in the same words; " +
			"410 ARTIFACT_DELETED for a block of a deleted document, 409 ID_AMBIGUOUS for a short id that two things carry. An item and " +
			"a link that the caller may not see are in no page and in no total. A restricted member reads the links of an issue and of a " +
			"document that they may see, and gets 403 RESTRICTED_MEMBER for any other thing and for two documents. " +
			referenceBlockIndexOwedDescription(),
		Resource: "references", Kind: routing.KindCollection,
		Query: issueReferencesV2Query{}, List: referencesV2List, Orders: refs.LinkedOrders,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: referencesV2{}},
		Refusals: referencesV2Refusals(),
		By:       core.CaseChoice{Fields: []string{"to", "from"}, Finds: []string{"id"}, Names: []string{"between", "document", "issue", "thing"}, Pick: served.referencesCase},
		Cases: core.Cases{
			"between":  {Entry: referencesV2Entry("/references/between-documents", routing.SightOpenOnly, referencesV2Query{}, served.listReferencesBetweenV2)},
			"document": {Entry: document, Path: map[string]string{"id": "id"}},
			"issue":    {Entry: referencesV2Entry("/references/into-issue", routing.SightFiltered, issueReferencesV2Query{}, served.listReferencesIntoIssueV2)},
			"thing":    {Entry: referencesV2Entry("/references/of-thing", routing.SightOpenOnly, referencesV2Query{}, served.listReferencesV2)},
		},
	}
})

func referencesV2Entry(pattern string, sight routing.SightClass, query any, handler http.HandlerFunc) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: pattern, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: sight,
		Read: core.ReadNoHistoryNoted("Writes nothing itself. For a caller that sent Dispatch-Trees: 1, the document of each text of a document's block that calls a footnote, " +
			"whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text " +
			"passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (DocsCompactionNote)."),
		Handler:  handler,
		Resource: "references", Kind: routing.KindCollection,
		Query: query, List: referencesV2List, Orders: refs.LinkedOrders,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: referencesV2{}},
		Refusals: referencesV2Refusals(),
	}
}

func referencesV2Refusals() []apicode.Refusal {
	return core.ListRefusals(
		apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		apicode.Refusal{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
		apicode.Refusal{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
		documentkit.IssueMissingRefusal, core.DocumentMissingRefusal, documentkit.BlockMissingRefusal, core.AskMissingRefusal,
		apicode.Refusal{Condition: apicode.CommentMissing, Code: apicode.CommentNotFound},
		apicode.Refusal{Condition: apicode.ComponentMissing, Code: apicode.ComponentNotFound},
		apicode.Refusal{Condition: apicode.GoingRequestMissing, Code: apicode.GoingRequestNotFound},
		apicode.Refusal{Condition: apicode.LensMissing, Code: apicode.LensNotFound},
		apicode.Refusal{Condition: apicode.LensKindNodeMissing, Code: apicode.LensKindNotFound},
		apicode.Refusal{Condition: apicode.RiskMissing, Code: apicode.RiskNotFound},
		apicode.Refusal{Condition: apicode.ConstraintMissing, Code: apicode.ConstraintNotFound},
		apicode.Refusal{Condition: apicode.ResultMissing, Code: apicode.ResultNotFound},
		apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal, core.DocumentServiceDownRefusal)
}
