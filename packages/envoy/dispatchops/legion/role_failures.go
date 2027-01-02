package legion

import (
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	// RoleSessionMax is the most bytes of the session id of an agent that holds a role.
	RoleSessionMax = 256
	// RoleFailureDetailMax is the most Unicode code points that the text of an agent failure holds.
	RoleFailureDetailMax = 2000
)

// RecordRoleFailure records one failure of an agent. Its handler checks the values of the body, since
// Huma would answer each wrong one INVALID_INPUT in the place of INVALID_BODY, which the daemon reads.
var RecordRoleFailure = routing.Declare(Operations, routing.Operation[RoleFailureRequest, RoleFailureAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/role-failures",
		Description: fmt.Sprintf("Record one failure of an agent of one of this issue's roles, as the Legion daemon of "+
			"the issue's project saw it, a bearer naming its session in actor: kind start_failed, a launch whose agent never "+
			"started to run, or process_lost, an agent that ran and whose process the daemon lost; role a name of the role "+
			"grammar, ^[a-z][a-z0-9-]{0,31}$, other than controller; task, optional, the id of the task the agent worked "+
			"(lowercase letters, digits and hyphens, at most 64 bytes); session, optional, the agent's session id, at most "+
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
			"Answers 201 {issue, event_id, seq, created_at, failure}. One issue holds one event for a role, task, launch "+
			"and kind, so a record of a failure that the issue already holds appends nothing and answers 200 with "+
			"the event that holds it, as that event's payload stands, whatever cause, detail, session or time the "+
			"repeat names. A failure outside its form is 400 INVALID_BODY, and nothing is recorded. 404 "+
			"ISSUE_NOT_FOUND for an issue that does not exist, once its rule admits the writer.",
			RoleSessionMax, RoleFailureDetailMax),
		DefaultStatus:    http.StatusCreated,
		SkipValidateBody: true,
	},
	Policy: routing.Policy{
		Versions:        routing.OnlyInternal,
		Internal:        routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Caller:          routing.Caller{Kind: routing.CallerLegionDaemon, Record: "the agent failures"},
		Sight:           routing.SightPath,
		FullMembersOnly: true,
		OwnProjectOnly:  true,
		Resource:        "role-failures",
		Kind:            routing.KindCollection,
		Scope:           routing.ScopeProject,
		ProjectOf:       routing.ProjectPathIssue,
		SharedKeysOf:    "POST /api/v2/issues/{key}/role-failures",
		NoCommand:       "program-only:role-failures",
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.RoleFailureNotTheDaemon, Code: apicode.StepWriter},
			{Condition: apicode.RoleFailureInvalid, Code: apicode.InvalidBody},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: RoleFailureRecorded{}}}},
})

type RoleFailureRequest struct {
	routing.Chain
	Issue string `path:"key"`
	Body  RoleFailureInput
}

// RoleFailureInput is one failure of an agent of one of the issue's roles, as the issue's daemon saw it.
type RoleFailureInput struct {
	Kind    string       `json:"kind" required:"true" enum:"start_failed,process_lost"`
	Role    string       `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Task    string       `json:"task" pattern:"^[a-z0-9][a-z0-9-]{0,63}$"`
	Session string       `json:"session" maxLength:"256"`
	Cause   string       `json:"cause" required:"true" pattern:"^[a-z][a-z0-9_]{0,63}$"`
	Detail  string       `json:"detail" maxLength:"2000"`
	Launch  int64        `json:"launch" required:"true" minimum:"1"`
	At      time.Time    `json:"at" required:"true"`
	Actor   *model.Actor `json:"actor"`
}

// RoleFailureAnswer is 201 for a failure that the write recorded, and 200 for one that the issue held.
type RoleFailureAnswer struct {
	Status int
	Body   RoleFailureRecorded
}

// RoleFailureRecorded is the issue event that holds the failure, by its id and its place in the issue's log.
type RoleFailureRecorded struct {
	Issue     string                            `json:"issue"`
	EventID   int64                             `json:"event_id" minimum:"1"`
	Seq       int                               `json:"seq" minimum:"1"`
	CreatedAt time.Time                         `json:"created_at"`
	Failure   model.IssueRoleFailedEventPayload `json:"failure"`
}
