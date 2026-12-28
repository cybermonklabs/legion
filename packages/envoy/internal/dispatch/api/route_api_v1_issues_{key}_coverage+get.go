package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/coverage",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "What each requirement of the issue's spec lacks: {issue, spec_artifact_id, has_plan, requirements, gaps}. The list starts with requirement blocks in document order and includes requirements from the conversation, each with its reference, its words, its block's node state (live where the store holds no row of the block, or where the reader may not see it), and how many checks and plan tasks of any document of the issue or of any descendant issue, at any status, name it in serves. A check or a plan task at node state proposed is a question still open and serves nothing yet, so it is not counted while it stays proposed; its state is read through the block kind's visibility predicate for the reader, so one the reader may not see is counted as live, and the count tells the reader nothing of its state. A requirement's text is its words with every word that writes a URL with a scheme dropped wherever it stands (a bare URL, an autolink to one), each dispatch:// address kept as written, and any other Markdown link keeping its text and losing its target; a caller that sent Dispatch-Trees: 1 is also given text_tree, the requirement's whole content as the tree a reader is shown, links and references kept. A settled conversation requirement reports a missing check or plan task even before the issue has a Plan. A document requirement reports a missing check immediately and a missing task only once the issue has a Plan. A gap names the node reference or the document block ID. With neither kind of requirement the answer says `the spec marks no requirements`. A requirement at node state proposed is a question still open and raises neither gap, and an approval request's answer names no gap for it either; one at settled or live is counted as every requirement is. Nothing is ever refused for a gap. This is not GET /api/v1/search/coverage, which reports how much of what meaning search ranks carries a vector." +
		"\n\n" +
		"Dispatch follows child_of links in one recursive walk, bounded by refs.IssueDepthCap.",
	Handler:   (*server).getIssueCoverage,
	Successor: successorIs(http.MethodGet, "/issues/{key}/coverage"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: docsCompactionNote},
	Shape:     routeShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
})
