package issueacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var EndLaunch = routing.Declare(Operations, routing.Operation[EndLaunchInput, EndLaunchAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/runs/{run}/launches/{number}/end",
		Description: "End the right of a launch to report, as the issue's own proven daemon or, for a task's launch, as the proven daemon of the project that runs the attempt. " +
			"retired ends a launch that has no report: where one is accepted or applied, the answer is that report, and the launch stays. " +
			"cancelled ends the launch whatever report stands. " +
			"checkout_mismatch ends a task's launch that never registered a session, because its worktree was not the one that it is for. " +
			"sealed also takes the number of a launch that Dispatch never got, so that no later call can use it; where a report is accepted, the answer is that report. " +
			"A repeat answers the end that stands. The launch's execution holds the proof that its processes have stopped.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerReportDaemon},
		FullMembersOnly: true,
		OutsideTeam:     routing.OutsideTeamOfRun,
		Resource:        "launches",
		Kind:            routing.KindItem,
		Key:             "{run}/{number}",
		NoRequestKey:    true,
		NoCommand:       "program-only:run-launch",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, noSessionProven, reportMissing, reportConflict,
			projectNotCovered,
		},
	},
})

type EndLaunchInput struct {
	routing.Chain
	Key    string `path:"key"`
	Run    string `path:"run"`
	Number string `path:"number"`
	Body   report.LaunchStop
}

type EndLaunchAnswer struct{ Body report.Retirement }

var ReadLaunch = routing.Declare(Operations, routing.Operation[ReadLaunchInput, ReadLaunchAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/issues/{key}/runs/{run}/launches/{number}",
		Description: "Say whether a confirmed launch of a task may still work on it. The daemon that runs the attempt sends X-Dispatch-Task-Session, " +
			"X-Dispatch-Task-Team and X-Dispatch-Task-Binding together, and then task_text holds the saved text too. " +
			"The launch's own worker proves its session and sends none of them. " +
			"task_text says when the text was saved and first read.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon, routing.Launcher}},
		Sight:           routing.SightPath,
		Caller:          routing.Caller{Kind: routing.CallerReportSession},
		FullMembersOnly: true,
		Read:            routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Resource:        "launches",
		Kind:            routing.KindItem,
		Key:             "{run}/{number}",
		NoCommand:       "program-only:task-workflow",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, noSessionProven, reportMissing, reportConflict,
			projectNotCovered,
		},
	},
})

type ReadLaunchInput struct {
	routing.Chain
	Key    string `path:"key"`
	Run    string `path:"run"`
	Number string `path:"number"`
	Task   string `query:"task" required:"true" doc:"The task that the launch is for."`
}

type ReadLaunchAnswer struct{ Body report.TaskLaunchEligibility }

var RecordExecution = routing.Declare(Operations, routing.Operation[RecordExecutionInput, RecordExecutionAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/runs/{run}/launches/{number}/execution",
		Description: "Record what the daemon that runs a task's launch has seen of it: the model that its worker runs on, its end, or the proof that its processes have stopped. " +
			"The daemon names its team's run and the launch's binding. A launch that has ended takes the record too. " +
			"A repeat succeeds and writes nothing, and a record that stands is not replaced.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerTaskExecutionDaemon},
		FullMembersOnly: true,
		Resource:        "launch-execution",
		Kind:            routing.KindSingleton,
		NoRequestKey:    true,
		NoCommand:       "program-only:launch-execution",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, reportMissing, reportConflict, projectNotCovered,
		},
	},
})

type RecordExecutionInput struct {
	routing.Chain
	Key    string `path:"key"`
	Run    string `path:"run"`
	Number string `path:"number"`
	Body   report.LaunchExecution
}

type RecordExecutionAnswer struct{ Body report.LaunchExecutionReceipt }
