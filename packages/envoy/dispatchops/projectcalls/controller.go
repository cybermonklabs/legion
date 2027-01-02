package projectcalls

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// PublishController stores the sessions of the project's controller.
var PublishController = routing.Declare(Operations, routing.Operation[ControllerInput, ControllerAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/projects/{key}/controller",
		Description: "Publish a Legion controller with status_session for status writes and session for P0 writes and its own project's settings writes. " +
			"Both take null, and two values that are not null name the same session. A body without status_session gives it the value of session. " +
			"Only this project's daemon, with its own broker credential naming the project and holding legion-status, publishes a session, and it sends a revision: 0 is valid with both sessions null alone. " +
			"A person may clear both sessions, and Dispatch ignores the revision that a person sends. " +
			"The answer is the controller as it stands, the last time session changed (written_at), and the highest revision that Dispatch took from the daemon. " +
			"A lower revision, or other sessions at the same revision, answers the controller as it stands and changes nothing. " +
			"At the same revision only the same sessions come back after a person cleared them. " +
			"A change of session appends a quiet project.controller_changed event.",
	},
	Policy: routing.Policy{
		Resource: "controller", Kind: routing.KindSingleton, Internal: calledBy(routing.LegionDaemon),
		SharedKeysOf: "PUT /api/v2/projects/{key}/controller",
		Caller:       routing.Caller{Kind: routing.CallerProjectController},
		Sight:        routing.SightProjectSettings, FullMembersOnly: true,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		GoingExempt: "publishing needs the project's proven daemon, and the bar must not propose a clear either",
		Refusals: []apicode.Refusal{
			undeclaredKey, projectMissing,
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject},
			{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
			{Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.ControllerClearNotTheDaemonOrAPerson, Code: apicode.RoleHolderForbidden},
		},
	},
})

type ControllerInput struct {
	routing.Chain
	Key  string `path:"key"`
	Body ProjectControllerInput
}

type ControllerAnswer struct {
	Body legion.ProjectControllerRecord
}

// ProjectControllerInput names the sessions of a project's controller, and who writes them.
type ProjectControllerInput struct {
	legion.ProjectControllerWrite
	Actor *model.Actor `json:"actor"`
}

// TransformSchema states the members that legion.ProjectControllerWrite keeps as they were sent, so that
// Dispatch tells a null one from an absent one.
func (ProjectControllerInput) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	for _, name := range []string{"session", "status_session"} {
		schema.Properties[name] = &huma.Schema{Type: huma.TypeString, MinLength: new(1), Nullable: true}
	}
	schema.Properties["revision"] = &huma.Schema{Type: huma.TypeInteger, Minimum: new(0.0)}
	return schema
}
