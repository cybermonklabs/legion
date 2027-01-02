package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/tasks/{task}/release", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Description: "Give a task back, in two steps. closed ends the take that holds the task, and its answer names the release and the launches whose end must be observed. " +
			"open lets a fresh take start once the work has ended. " +
			"The executing team's proven daemon sends both, and so can a signed-in person. " +
			"For a selected task that nobody took, the issue's own proven daemon or a signed-in person sends them, without team_run and attempt. " +
			"For such a task, closed names no release_id, and open names an empty list in ended. " +
			"The daemon repeats a close under the release_id that it chose. open takes an Idempotency-Key and closed takes none.",
		Resource: "release", Kind: routing.KindSingleton, Key: "{task}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: report.TaskReleaseInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.TaskRelease{}},
		By:    core.CaseChoice{Value: "state"},
		Cases: core.Cases{"closed": {Entry: closeTaskRow(s)}, "open": {Entry: openTaskRow(s)}},
	}
})
