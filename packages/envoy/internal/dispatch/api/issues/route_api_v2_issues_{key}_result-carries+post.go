package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var RoutePostIssuesKeyResultCarries = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/result-carries", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Sight:       core.SightPathForAPI,
		Description: resultCarryDescription + " Answers 201 with the stored result and its line. A closed issue only takes a carry of an after_merge or default_branch check (409 ISSUE_CLOSED). A check reworded at each attempt gives 409 CHECK_CONTENDED, with nothing recorded.",
		Going:       goingapi.Declared{Row: "Carry a pass to", Words: map[string]string{"carried_from": "earlier commit", "check": "check", "commit": "commit"}, Example: "the lint pass still holds on the new commit, carry it over"},
		Handler:     (&Server{Server: s}).recordResultCarry,
		Resource:    "result-carries", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: checkkit.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals:    carryResultRefusals(core.OwnerBusyRefusal, core.IssueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
		RefusalForm: core.RefusalProblem,
	}
})
