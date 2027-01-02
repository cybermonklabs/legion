package issueacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var SettleReport = routing.Declare(Operations, routing.Operation[SettleReportInput, SettleReportAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/runs/{run}/reports/{receipt}/settle",
		Description: "Settle an accepted report, as the issue's own proven daemon. applied says that the daemon has applied it. " +
			"returned gives it back with a reason, and the launch that sent it can then send a correction while it is the current one. " +
			"The report stays readable. A repeat answers the same receipt and writes nothing, and a settled report does not change to the other state.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerReportDaemon},
		FullMembersOnly: true,
		Resource:        "reports",
		Kind:            routing.KindItem,
		Key:             "{run}/{receipt}",
		NoRequestKey:    true,
		NoCommand:       "program-only:run-report",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, noSessionProven, reportMissing, reportConflict,
			projectNotCovered,
		},
	},
})

type SettleReportInput struct {
	routing.Chain
	Key     string `path:"key"`
	Run     string `path:"run"`
	Receipt string `path:"receipt"`
	Body    report.Settlement
}

type SettleReportAnswer struct{ Body report.Receipt }
