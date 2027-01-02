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
		Going: goingapi.Declared{Row: "Close the custody of a task of", Words: goingReleaseWords, Example: "close the custody of the build task"},

		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release/close", Caller: routing.Caller{Kind: routing.CallerTaskRelease}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, FullMembersOnly: true, OutsideTeam: routing.OutsideTeamWithAttempt, Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Description: "Close held custody of the entire task as a signed-in person or as its executing team's proven daemon. " +
			"A daemon can supply the release ID it will use to retry that close. " +
			"For an untaken selected task, omit the team run, attempt and release ID and use the issue's own proven daemon or a signed-in person's credential. " +
			"The reply identifies the release and the launches whose end must be observed before opening it.",
		Handler: (&Server{Server: s}).closeTask, Resource: "close", Kind: routing.KindSingleton, Key: "{task}",
		Body:         routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskCloseInput{}},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		NoRequestKey: true, NoCommand: "program-only:task-workflow",
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal,
			legionkit.RunReportMissingRefusal, legionkit.RunReportConflictRefusal,
			core.ProjectNotCoveredRefusal},
	}
})
