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
			"A retry under the same Idempotency-Key returns the first answer, a refusal included, and changes nothing; a request under a new key, or without one, is decided on current state.",
		Handler: (&Server{Server: s}).openTask, Resource: "open", Kind: routing.KindSingleton, Key: "{task}",
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskOpenInput{}},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal, core.IssueClosedRefusal},
	}
})
