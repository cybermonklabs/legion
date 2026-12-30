package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/handback", Caller: core.CallerRule{Kind: core.CallerReportDaemonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI, OutsideTeam: core.OutsideTeamWithAttempt, Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Description: "Give a held task back for a fresh take after the team stops before its launch starts, as the executing team's proven daemon. " +
			"Send the team run, the attempt, the one launch the team reserved with its binding ID, and the release ID to use on a retry. " +
			"Dispatch either holds that launch unregistered, with that binding and a recorded not_started scope end, or never received it. " +
			"The task stays open: in one write Dispatch retires the attempt's launches and frees the task, and never closes it. " +
			"Any other held state answers 409 TASK_HANDBACK_MISMATCH and writes nothing; then close the task. A retry after the hand back returns the same release.",
		Handler: (&Server{Server: s}).handBackTask, Resource: "handback", Kind: core.KindSingletonForAPI, Key: "{task}",
		Body:         core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: report.TaskHandbackInput{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.IssueMissingRefusal, core.RunReportInputRefusal, core.RunReportForbiddenRefusal,
			core.RunReportMissingRefusal, core.RunReportConflictRefusal, taskHandbackMismatchRefusal},
	}
})
