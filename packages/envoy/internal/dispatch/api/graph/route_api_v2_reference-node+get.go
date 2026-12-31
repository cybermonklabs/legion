package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/reference-node", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  core.ReadNoHistoryNoted("Writes nothing itself. For a caller that sent Dispatch-Trees: 1, the document of a text of a document's block that calls a footnote, whose bytes stand at two or more starts in its outermost container's text, two of which write different prefixes, or whose placement in that text passed the request's budget of placement work, is read through the document service, whose cold read may queue a compaction (docsCompactionNote)."),
		Description: "One node of the reference graph, the one that to=<dispatch ref> names: the node that GET " +
			"/api/v2/references?to= answers as its node member, with the same members, and no edge read. to names an issue, a document, a " +
			"block, an ask, a comment, a message or any other node that a dispatch:// reference can name. A block's node " +
			"holds its full current text, and a pinned address, #b-<id>@v<N>, also answers pin: the block as that version " +
			"or revision held it. The address of a document that a pre-mortem's conversion moved to a lens answers the lens, " +
			"while the caller may see that lens. A caller that sent Dispatch-Trees: 1 is also given text_tree, the text as the tree a " +
			"reader is shown. The answer carries an ETag; If-None-Match answers 304. 400 INVALID_REFERENCE for no to and for " +
			"one that is no dispatch:// reference; 404 NOT_FOUND for a node nothing holds and, in the same words, for a node " +
			"the caller may not read; 410 ARTIFACT_DELETED for a block of a deleted document; 409 ID_AMBIGUOUS for a short id " +
			"two items carry. The parent or the issue_key that the node names is withheld where the caller may not read it: the " +
			"parent is null and the issue_key is left out. A restricted member gets 403 RESTRICTED_MEMBER. " + referenceBlockIndexOwedDescription(),
		Handler:  (&Server{Server: s}).getReferenceNodeV2,
		Resource: "reference-node", Kind: core.KindReportForAPI,
		Query: referenceNodeV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.GraphNodeRead{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, referenceInvalidRefusal,
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			core.RefPrefixAmbiguousRefusal, core.DocumentDeletedRefusal, core.DocumentServiceDownRefusal,
		},
		RefusalForm: core.RefusalProblem,
	}
})
