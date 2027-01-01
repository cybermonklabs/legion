package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/coverage", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/issues/{key}/coverage"),
		Description: "What each requirement of the issue's spec lacks. " +
			"A requirement is a `requirement` block of the spec; requirements lists them in document " +
			"order, each with its reference, its words - a link's text, never its target, and each dispatch:// address " +
			"as written - and how many `check` and " +
			"`plan_task` blocks of any document of the issue or of any descendant issue, at any status, name it in " +
			"serves. gaps is one line per gap - `<block id> has no check`, and `<block id> has no plan task` only once " +
			"the issue has a plan document - or the single line `the spec marks no requirements` for an issue with no " +
			"spec (spec_artifact_id \"\") or a spec that marks none. " +
			"Then come the lines of the issue's conversation tree: one per requirement of the tree that a person settled, in the order they were made, `dispatch://requirement/<id> has no check` where no check node whose accepted version a person settled serves it, and `dispatch://requirement/<id> has no plan task` where the issue has a plan document and no plan task, of any document of the issue or of any descendant issue, at node state other than proposed, names it in serves; then `<task id> serves no requirement` for each task of the issue's plan, at node state other than proposed, whose serves names no requirement block and no requirement node. A requirement or a check whose change waits for a person counts as it was settled; a proposed requirement raises no line and a proposed check serves nothing yet. The tree's requirements are not listed in requirements, an issue whose tree holds a proposed or settled requirement does not read `the spec marks no requirements`, and an approval request's answer names none of these lines. " +
			"Nothing is ever refused for a gap. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getIssueCoverageV2,
		Resource: "coverage", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
