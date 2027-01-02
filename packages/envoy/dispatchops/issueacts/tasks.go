package issueacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var ReleaseTask = routing.Declare(Operations, routing.Operation[ReleaseTaskInput, ReleaseTaskAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/tasks/{task}/release",
		Description: "End the work on a task, in two acts that state names. closed ends the custody of the whole task, and the answer names the release and the launches whose end the caller must observe. " +
			"open then gives the closed task free for a fresh take, under the same release and with the proof of each of those ends. " +
			"A signed-in person, the proven daemon of the team that took the task, or, for a task that nobody took, the issue's own proven daemon sends them. " +
			"A repeat with the same release answers the release and changes nothing.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerTaskRelease},
		FullMembersOnly: true,
		OutsideTeam:     routing.OutsideTeamWithAttempt,
		Resource:        "release",
		Kind:            routing.KindSingleton,
		Key:             "{task}",
		NoCommand:       "program-only:task-workflow",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, reportMissing, reportConflict,
			projectNotCovered, issueClosed,
		},
	},
})

type ReleaseTaskInput struct {
	routing.Chain
	Key  string `path:"key"`
	Task string `path:"task"`
	Body report.TaskReleaseInput
}

type ReleaseTaskAnswer struct{ Body report.TaskRelease }

var HandBackTask = routing.Declare(Operations, routing.Operation[HandBackTaskInput, HandBackTaskAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/tasks/{task}/hand-back",
		Description: "Give a held task back, open for a fresh take, as the proven daemon of the team that took it. It is for a team that stopped before the one launch that it reserved has started. " +
			"Dispatch either holds that launch with no session, with the same binding and with the proof that it never started, or never got it. " +
			"One write ends the attempt's launches and frees the task, and the task is never closed. " +
			"Any other state is refused with TASK_HANDBACK_MISMATCH and changes nothing; the team then closes the task. " +
			"A repeat with the same release id answers the same release.",
	},
	Policy: routing.Policy{
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Sight:           routing.SightPath,
		Scope:           routing.ScopeProject,
		Caller:          routing.Caller{Kind: routing.CallerTaskRelease},
		FullMembersOnly: true,
		OutsideTeam:     routing.OutsideTeamWithAttempt,
		Resource:        "hand-back",
		Kind:            routing.KindSingleton,
		Key:             "{task}",
		NoCommand:       "program-only:task-workflow",
		Refusals: []apicode.Refusal{
			undeclaredKey, issueMissing, inputInvalid, reportForbidden, reportMissing, reportConflict,
			{Condition: apicode.TaskHandbackCensusDiffers, Code: apicode.TaskHandbackMismatch},
			projectNotCovered,
		},
	},
})

type HandBackTaskInput struct {
	routing.Chain
	Key  string `path:"key"`
	Task string `path:"task"`
	Body report.TaskHandBackInput
}

type HandBackTaskAnswer struct{ Body report.TaskRelease }
