package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/coverage", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/issues/{key}/coverage"),
		Description: "What each requirement of the issue's spec lacks. " +
			"A requirement is a `requirement` block of the spec; requirements lists them in document " +
			"order, each with its reference, its words - a link's text, never its target, and each dispatch:// address " +
			"as written - its block's node state, and how many `check` and " +
			"`plan_task` blocks of any document of the issue or of any descendant issue, at any status, name it in " +
			"serves. A check or a plan task at node state proposed is a question still open and is not counted. " +
			"gaps is one line per gap - `<block id> has no check`, and `<block id> has no plan task` only once " +
			"the issue has a plan document - or the single line `the spec marks no requirements` for an issue with no " +
			"spec (spec_artifact_id \"\") or a spec that marks none. A requirement at node state proposed is a question " +
			"still open and raises neither gap. Settled and live requirements count normally. " +
			"A missing requirement state reads live. A state hidden by the block kind's visibility predicate also reads live. " +
			"The same predicate governs a check's or plan task's proposed state. A hidden state counts as live, revealing nothing of that state. " +
			"Requirement text drops words containing a URL with a scheme, including bare URLs and autolinks, but preserves dispatch:// addresses. " +
			"Other Markdown links keep their words and lose their targets. Dispatch-Trees: 1 adds text_tree with the complete displayed content, links and references. " +
			fmt.Sprintf("The route follows child_of links in one recursive walk, bounded to %d levels. ", refs.IssueDepthCap) +
			"An approval request names no gap for a proposed requirement either. Nothing is ever refused for a gap. " +
			"This is ordinary requirement coverage, not GET /api/v2/search-coverage, which reports meaning-search vector coverage. 404 ISSUE_NOT_FOUND.",
		Handler:  s.getIssueCoverageV2,
		Resource: "coverage", Kind: kindReport,
		Shape:    routeShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
		Refusals: documentRefusals(undeclaredKeyRefusal, issueMissingRefusal),
	}
})
