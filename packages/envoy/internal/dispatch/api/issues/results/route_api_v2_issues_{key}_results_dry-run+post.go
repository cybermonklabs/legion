package results

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{LeftOut: "it is the dry run of a result's record and changes nothing"},

		Method: http.MethodPost, Pattern: "/issues/{key}/results/dry-run", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightPath,
		OwnerRules: []ownerrule.Rule{store.OwnerJudgesChecks},
		Description: "The dry run of a result's record: the body POST /api/v2/issues/{key}/results takes, refused as " +
			"the record refuses it before it writes, and otherwise " +
			"answered 200 line, " +
			"the result line the record would answer, with nothing recorded and no event appended. " +
			checkkit.ResultLineText + " A closed issue, " +
			"a screenshot and a check reworded while the record writes are refused by the record alone. " +
			"A pass of a check of any when whose negative_control is absent, empty or whitespace alone is 400 " +
			"NEGATIVE_CONTROL_REQUIRED, asked once the check is resolved, so after 400 UNKNOWN_CHECK; the record " +
			"asks it again after 409 ISSUE_CLOSED. 404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).dryRunIssueResultV2,
		Resource: "dry-run", Kind: routing.KindComputation, DelegationRead: true,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: checkkit.CheckResultInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: checkResultDryRun{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: checkResultRefusals(),
	}
})
