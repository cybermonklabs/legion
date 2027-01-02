package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/runs/{run}/launches/{number}", Caller: routing.Caller{Kind: routing.CallerReportDaemon}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamOfRun,
		Description: "Retire the exact launch as the issue's own proven daemon or, for a task launch, as the proven daemon of the project that executes its attempt. Ordinary retirement answers {receipt} for an unretired launch with an accepted or applied report. " +
			"If Dispatch can replace a legacy component checkout with its exact recorded join, ordinary retirement keeps its waiting report as history and leaves the original answer unchanged. " +
			"With cancel=true, retire the launch even if a report stands. The receipt stays unchanged and readable. " +
			"With downgrade=true, an unretired launch with an accepted report normally answers {receipt}. " +
			"If the daemon finds an accepted step report obsolete, it can supply its exact ID as obsolete_receipt to return it with a reason in the retirement transaction. " +
			"Downgrade retirement also returns an accepted step report stranded by an earlier retirement. A task receipt cannot be returned. An absent launch is sealed against a later first bind. " +
			"A verified retirement or seal answers {retired:true}. The downgrade and cancel options are mutually exclusive. " +
			"With result=checkout_mismatch, require X-Dispatch-Task-Binding for the exact launch and return the recorded result. " +
			"The result option cannot be combined with cancel or downgrade. " +
			"Ordinary retirement returns 404 for an absent launch and answers with the stored result or {} for a retired launch. " +
			"A retired step launch cannot submit a new report; a retired task launch can submit authenticated history but not a new current report.",
		Handler: (&Server{Server: s}).deleteRunLaunch, Resource: "launches", Kind: routing.KindItem, Key: "{run}/{number}",
		Query: runLaunchRetirementQuery{}, Shape: core.RouteShape{Status: http.StatusOK, Response: report.Retirement{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, NoRequestKey: true, NoCommand: "program-only:run-launch",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			core.RunReportNoSessionRefusal, legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal},
	}
})
