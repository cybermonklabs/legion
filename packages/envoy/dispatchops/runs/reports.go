package runs

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// LatestReceipt names the newest report of a run in the place of a receipt.
const LatestReceipt = "latest"

var ReadReport = routing.Declare(Operations, routing.Operation[ReadReportInput, ReadReportAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/runs/{run}/reports/{receipt}",
		Description: "Read one report of a run in its current state, by its receipt. " +
			"The receipt latest is the run's newest accepted, returned or applied report if it has one, or its newest historical report. " +
			"Only the issue's own proven daemon or the report's proven worker can read it. " +
			"A run with no report answers latest with 404 RUN_HAS_NO_REPORT, and a receipt that the run does not hold is 404 RUN_REPORT_NOT_FOUND: " +
			"both to a caller who sees the project or is its daemon. A person gets 403. Another session gets 403, and 404 ISSUE_NOT_FOUND for an issue that it does not see. " +
			"For an issue that the caller sees, a token that does not cover its project gets 403, whether or not the run has a report. " +
			"With Dispatch-Trees: 1, field_trees holds the display trees of the body.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon, routing.Worker}},
		Resource:        "reports",
		Kind:            routing.KindItem,
		Key:             "{run}/{receipt}",
		Caller:          routing.Caller{Kind: routing.CallerReportSession},
		Sight:           routing.SightPath,
		FullMembersOnly: true,
		Read:            routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		NoCommand:       "program-only:run-report",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, reportInput, reportForbidden, noSessionProven, reportMissing,
			{Condition: apicode.RunWithoutReport, Code: apicode.RunHasNoReport},
			projectNotCovered,
		},
	},
})

type ReadReportInput struct {
	routing.Chain
	Key     string `path:"key"`
	Run     string `path:"run"`
	Receipt string `path:"receipt"`
	Trees   string `header:"Dispatch-Trees" doc:"1 adds field_trees, the display trees of the report's body."`
}

type ReadReportAnswer struct{ Body ReceiptWithTrees }

// ReceiptWithTrees is a report with the display trees of its body, where the request asked for them.
type ReceiptWithTrees struct {
	report.Receipt
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}
