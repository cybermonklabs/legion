package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Open a closed task of", Words: goingReleaseWords, Example: "reopen the closed test task"},

		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/open", Caller: routing.Caller{Kind: routing.CallerTaskRelease}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamWithAttempt, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Description: "Open a closed task for a fresh take using its standing release ID, as a signed-in person or as its executing team's proven daemon. " +
			"The executing daemon sends the team run and each confirmed launch with its binding ID after the work ends. " +
			"A signed-in person who verifies that the executing daemon and task processes have stopped sends the team run and launch identities with verified_team_stop. " +
			"For an untaken selected task, the issue's own proven daemon or a signed-in person sends an empty launch list and omits the team run. " +
			"With hand_back the executing team's proven daemon asks for the hand-back act instead, for a held task whose team stopped before the one launch it reserved started: " +
			"it sends the team run, an empty launch list, the release ID to use on a retry, and in hand_back the attempt it holds and that launch with its binding ID. " +
			"Dispatch either holds that launch unregistered, with that binding and a recorded not_started scope end, or never received it. " +
			"The task stays open: in one write Dispatch retires the attempt's launches and frees the task, and never closes it. " +
			"Any other held state answers 409 TASK_HANDBACK_MISMATCH and writes nothing; then close the task. " +
			"A repeat of the act after the hand back, with the same release ID, returns the same release. " +
			"A retry under the same Idempotency-Key returns the first answer, a refusal included, and changes nothing; a request under a new key, or without one, is decided on current state.",
		Handler: (&Server{Server: s}).openTask, Resource: "open", Kind: routing.KindSingleton, Key: "{task}",
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskOpenInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal, taskHandbackMismatchRefusal,
			core.ProjectNotCoveredRefusal, core.IssueClosedRefusal},
	}
})
