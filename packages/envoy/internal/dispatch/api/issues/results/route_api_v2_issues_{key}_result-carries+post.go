package results

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostIssuesKeyResultCarries = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Carry a pass to", Words: map[string]string{"carried_from": "earlier commit", "check": "check", "commit": "commit"}, Example: "the lint pass still holds on the new commit, carry it over"},

		Method: http.MethodPost, Pattern: "/issues/{key}/result-carries", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightPath,
		OwnerRules:  []ownerrule.Rule{store.OwnerJudgesChecks},
		Description: resultCarryDescription + " Answers 201 with the stored result and its line. A closed issue only takes a carry of an after_merge or default_branch check (409 ISSUE_CLOSED). A check reworded at each attempt gives 409 CHECK_CONTENDED, with nothing recorded.",
		Handler:     (&Server{Server: s}).recordResultCarry,
		Resource:    "result-carries", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: checkkit.CarryCheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: carryResultRefusals(core.OwnerBusyRefusal, core.IssueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
	}
})
