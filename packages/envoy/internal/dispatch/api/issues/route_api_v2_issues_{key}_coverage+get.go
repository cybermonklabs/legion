package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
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
			"spec (spec_artifact_id \"\") or a spec that marks none. Nothing is ever refused for a gap. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getIssueCoverageV2,
		Resource: "coverage", Kind: routing.KindReport,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: displaymodel.IssueCoverage{}},
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
