package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/coverage",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "What each requirement of the issue's spec lacks: {issue, spec_artifact_id, has_plan, requirements, gaps}. A requirement is a `requirement` block of the spec; requirements lists them in document order, each with its reference, its words, its block's node state (live where the store holds no row of the block, or where the reader may not see it), and how many `check` and `plan_task` blocks of any document of the issue or of any descendant issue, at any status, name it in serves. A check or a plan task at node state proposed is a question still open and serves nothing yet, so it is not counted while it stays proposed; its state is read through the block kind's visibility predicate for the reader, so one the reader may not see is counted as live, and the count tells the reader nothing of its state. A requirement's text is its words with every word that writes a URL with a scheme dropped wherever it stands (a bare URL, an autolink to one), each dispatch:// address kept as written, and any other Markdown link keeping its text and losing its target; a caller that sent Dispatch-Trees: 1 is also given text_tree, the requirement's whole content as the tree a reader is shown, links and references kept. gaps is one line per gap - `<block id> has no check`, and `<block id> has no plan task` only once the issue has a plan document - or the single line `the spec marks no requirements` for a spec that marks none. Then come the lines of the issue's conversation tree: one per requirement of the tree that a person settled, in the order they were made, `dispatch://requirement/<id> has no check` where no check node whose accepted version a person settled serves it, and `dispatch://requirement/<id> has no plan task` where the issue has a plan document and no plan task, of any document of the issue or of any descendant issue, at node state other than proposed, names it in serves; then `<task id> serves no requirement` for each task of the issue's plan, at node state other than proposed, whose serves names no requirement block and no requirement node. A requirement or a check whose change waits for a person counts as it was settled; a proposed requirement raises no line and a proposed check serves nothing yet. The tree's requirements are not listed in requirements, an issue whose tree holds a proposed or settled requirement does not read `the spec marks no requirements`, and an approval request's answer names none of these lines. A requirement at node state proposed is a question still open and raises neither gap, and an approval request's answer names no gap for it either; one at settled or live is counted as every requirement is. Nothing is ever refused for a gap. This is not GET /api/v2/search-coverage, which reports how much of what meaning search ranks carries a vector." +
		"\n\n" +
		"Dispatch follows child_of links in one recursive walk, bounded by refs.IssueDepthCap.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getIssueCoverage(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues/{key}/coverage"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: core.DocsCompactionNote},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
})
