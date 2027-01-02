package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/task", Caller: routing.Caller{Kind: routing.CallerReportSession}, Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionWorker}},
		Sight:    routing.SightOwn,
		Read: routing.Read{Writes: routing.ReadWritesState, AsOf: routing.AsOfNoHistory,
			WriteNote: "The first read of a launch's text records its time in workflow_launch_task_texts.read_at."},
		Description: "Read the task of the session the path names, with that session's own proven credential: its issue, its key in the plan, " +
			"the attempt, the launch, the binding, the team's run and the text that the daemon saved when it confirmed the launch. " +
			"A launch is open while it may still work on its task and no report of it stands. " +
			"Any open launch whose text and inputs are ready answers 200, also when a newer launch was taken from the session: " +
			"of several, the one whose text the session read first, and else the one whose text was saved first. " +
			"So a repeat after a lost answer reads the same launch. " +
			"reported=<attempt>:<launch>, which can come more than once, leaves out a launch whose report is on its way, also one that was taken since. " +
			"It has no effect for a launch that is not the session's. " +
			"NO_TASK_READY says that no launch is open, or that none of the open ones is ready. " +
			"TASK_LAUNCH_TAKEN says that none is open and that the newest was taken from the session: it was retired, or its task was stopped, changed, released or given to another agent. " +
			"That answer names the launch in attempt and launch, beside code and error. " +
			"A launch on an issue that the session may not see is left out of all of this. " +
			"The first read of a launch records its time, which says only that the worker asked.",
		Handler: (&Server{Server: s}).readAgentTask, Resource: "task", Kind: routing.KindSingleton,
		Query: agentTaskQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: report.AgentTask{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: taskLaunchTaken{}}}},
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, legionkit.RunReportInputRefusal, legionkit.RunReportForbiddenRefusal, core.RunReportNoSessionRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.NoTaskIsReady, Code: apicode.NoTaskReady}, {Condition: apicode.NewestLaunchTaken, Code: apicode.TaskLaunchTaken},
			core.ProjectNotCoveredRefusal},
	}
})
