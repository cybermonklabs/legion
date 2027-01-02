package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/role-failures", Caller: routing.Caller{Kind: routing.CallerLegionDaemon, Record: "the agent failures"}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.LegionDaemon}},
		Sight:    routing.SightPath, FullMembersOnly: true,
		Description: fmt.Sprintf("Record one failure of an agent of one of this issue's roles, as the Legion daemon of "+
			"the issue's project saw it, a bearer naming its session in actor: kind start_failed, a launch whose agent never "+
			"started to run, or process_lost, an agent that ran and whose process the daemon lost; role a name of the role "+
			"grammar, ^[a-z][a-z0-9-]{0,31}$, other than controller; task, optional, the id or the key of the task the agent "+
			"worked, such as default/planner, @plan or <ISSUE>/plan-md#produce@1, at most %d bytes with no control character; "+
			"task_issue, optional beside task, the key of another issue that holds that task, where a team of this issue took "+
			"a task of another issue, which a task_issue of this issue leaves out; where task_issue is absent or this issue, a task "+
			"key whose part before its first slash is the key of another issue names that issue as its task_issue; session, "+
			"optional, the agent's session id, at most "+
			"%d bytes; cause one word of ^[a-z][a-z0-9_]{0,63}$ that says why, such as launch_refused, never_registered, "+
			"died or provider_error; detail, optional, at most %d characters; launch the daemon's number of the launch, a "+
			"whole number from 1; and at the time the daemon saw the failure, an RFC 3339 time that Dispatch keeps in UTC. "+
			"Only the issue's project's daemon records: the actor must be session legion-daemon:<PROJECT> of the issue's "+
			"project, on a credential that acts for no person, or on the daemon's own broker token, which holds "+
			"legion-status and proves that session; any other actor is 403 STEP_WRITER, or 403 ACTOR_SESSION_MISMATCH "+
			"where the token proves another session, and a broker token of another "+
			"project is 403 PROJECT_SCOPE. A record appends one issue event, issue.role_failed, whose payload is the "+
			"failure with the issue's key, as the daemon's actor and at the time of the write; GET "+
			"/api/v2/issues/{key}/events serves it with the issue's other events. The event is quiet and notifies "+
			"nobody: it makes no Inbox item, no Envoy notice and no delivery, and the write takes a closed issue. "+
			"Answers 201 {issue, event_id, seq, created_at, failure}. One issue holds one event for a role, task, task "+
			"issue, launch and kind, so a record of a failure that the issue already holds appends nothing and answers "+
			"200 with the event that holds it, as that event's payload stands, whatever cause, detail, session or time "+
			"the repeat names. A failure outside its form, or a task_issue whose task no team of this issue took, is "+
			"400 INVALID_BODY, and nothing is recorded; a task_issue that does not exist answers as one the daemon may "+
			"not see. A reader who may not see the project of task_issue, or of an issue key in task, reads the event "+
			"without task and task_issue. 404 ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer.",
			roleFailureTaskMax, maxRoleHolderSessionBytes, roleFailureDetailMax),
		Handler:  (&Server{Server: s}).recordRoleFailure,
		Resource: "role-failures", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: roleFailureInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: roleFailureRecorded{},
			Also: []routing.StatusBody{{Status: http.StatusOK, Body: roleFailureRecorded{}}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, OwnProjectOnly: true,
		NoCommand: "program-only:role-failures",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RoleFailureNotTheDaemon, Code: apicode.StepWriter},
			{Condition: apicode.RoleFailureInvalid, Code: apicode.InvalidBody},
		},
	}
})
