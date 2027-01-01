package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/projects/{key}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightProjectSettingsForAPI,
		Description: "Change a project, a " +
			"bearer naming its session in actor; a patch naming default_assignee or proven_sessions false from a " +
			"credential that holds the person scope is written as the person the credential acts for instead, with " +
			"the session that credential proved or the session query parameter names, and its actor is ignored. " +
			"default_assignee, default_repository and proven_sessions " +
			"are settings, so a body naming any of them at all, null included, needs the settings scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise). Where the project's daemon runs under dispatch_token_broker with controller_p0 on, " +
			"which binds the controller for P0 and settings writes, the project's registered Legion controller writes default_assignee and " +
			"proven_sessions without the settings scope, on a broker credential that proves the controller's session, " +
			"for its own project alone; a controller replaced or cleared before the write commits is refused 403 " +
			"OAUTH_SCOPE_REQUIRED and nothing is written. default_assignee moves " + projectDefaultAssigneeText + " to another " +
			"person, the email of a person who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), and appends " +
			"settings.project_default_assignee.updated naming the people; since a project always names a " +
			"person, the default cannot be cleared (null leaves it as it stands). gated_steps publishes the " +
			"design-gate steps the Legion deployment that serves the project gates, a list of decisions, criteria and " +
			"spec in the order it gates them or [] for none, which needs no scope: the deployment's daemon writes it at " +
			"every boot. default_repository sets " + projectDefaultRepositoryText + ": \"owner/name\" sets it, read " +
			"lowercase with one trailing .git trimmed, and null clears it. The default " +
			"belongs to the deployment, so a credential scoped to one project is refused it (403 " +
			"PROJECT_SCOPE_DEPLOYMENT), the project this path names included. proven_sessions turns the project's " +
			"proven-sessions setting on (true) or off (false): with it on, a role-holder publication passes only on " +
			"a credential that proves legion-daemon:<project>, or legion-daemon:<P> of another project's daemon on a " +
			"broker token that names P (403 ROLE_HOLDER_NOT_PROVEN otherwise). Where the child-status rule applies, " +
			"setting a child to todo as architect requires both the architect's own credential and a holder published " +
			"with the daemon's proof. The same proof is needed for the architect exception when a child inherits " +
			"priority zero, and to record a result with a role. " +
			"After every Dispatch replica runs this release, restart the project's Legion daemon with its own " +
			"broker token. Wait for its boot publications to record proof for each issue with a live role claim " +
			"before enabling the setting. A token scoped to one project gets 403 PROJECT_SCOPE for a project that " +
			"does not exist and for a private project that it does not name or that the person it acts for does not see. The event of proven_sessions false names " +
			"its writer. A list, a default repository or a setting the project already holds changes " +
			"nothing and appends no event; another appends project.updated. A body that names none of the " +
			"fields with a value (a null default_assignee, gated_steps or proven_sessions names nothing; a null " +
			"default_repository clears it), a blank default_assignee, a step that is none of the three or is named " +
			"twice, and a default_repository that is not a repository GitHub could hold are 400 INVALID_PROJECT. Every field is " +
			"written in one transaction. Answers the project as GET /api/v2/projects lists it, with default_assignee " +
			"where the patch named it. 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).patchProjectV2,
		Resource: "projects", Kind: core.KindItemForAPI, Key: "{key}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: PatchProjectV2Input{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: projectV2{}},
		Authorities: append(routing.AnyoneChanges("gated_steps"), []core.AuthorityRuleForAPI{
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "default_assignee"}, Scopes: core.SettingsScope, Alternative: core.ControllerRuleForAPI},
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "default_repository"}, Scopes: core.SettingsScope},
			{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "proven_sessions"}, Scopes: core.SettingsScope, Alternative: core.ControllerRuleForAPI},
		}...),
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ProjectMissingRefusal, core.ProjectInputRefusal, core.AssigneeNotSignedInRefusal,
			{Condition: apicode.DeploymentMemberScoped, Code: apicode.ProjectScopeDeployment},
		},
		Going:       goingapi.Declared{Own: goingapi.OwnAccess, Row: "Change", Words: map[string]string{"default_assignee": "default assignee", "default_repository": "default repository", "proven_sessions": "proven sessions"}, Example: "rename the WEB project to Operations"},
		RefusalForm: core.RefusalProblem,
	}
})
