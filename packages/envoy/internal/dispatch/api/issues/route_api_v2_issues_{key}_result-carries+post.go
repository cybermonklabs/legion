package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePostIssuesKeyResultCarries = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/result-carries", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightPath,
		Description: resultCarryDescription + " Answers 201 with the stored result and its line. A closed issue only takes a carry of an after_merge or default_branch check (409 ISSUE_CLOSED). A check reworded at each attempt gives 409 CHECK_CONTENDED, with nothing recorded.",
		Handler:     (&Server{Server: s}).recordResultCarry,
		Resource:    "result-carries", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: checkkit.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals:    carryResultRefusals(core.OwnerBusyRefusal, core.IssueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
		RefusalForm: routing.RefusalProblem,
	}
})
