package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/projects/{key}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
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
			"OAUTH_SCOPE_REQUIRED and nothing is written, unless a repeat under the same Idempotency-Key took the key " +
			"over while this write ran: 409 KEY_IN_FLIGHT answers first, and nothing is written either. default_assignee moves " +
			projectDefaultAssigneeText + " to another " +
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
			"does not exist and for a private project that it does not name. The event of proven_sessions false names " +
			"its writer. A list, a default repository or a setting the project already holds changes " +
			"nothing and appends no event; another appends project.updated. A body that names none of the " +
			"fields with a value (a null default_assignee, gated_steps or proven_sessions names nothing; a null " +
			"default_repository clears it), a blank default_assignee, a step that is none of the three or is named " +
			"twice, and a default_repository that is not a repository GitHub could hold are 400 INVALID_PROJECT. Every field is " +
			"written in one transaction. Answers the project as GET /api/v2/projects lists it, with default_assignee " +
			"where the patch named it. 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.patchProjectV2,
		Resource: "projects", Kind: kindItem, Key: "{key}",
		Body:  requestBody{Kind: bodyJSON, Type: patchProjectV2Input{}},
		Shape: routeShape{Status: http.StatusOK, Response: projectV2{}},
		// Each member that writes a setting needs the settings scope, whatever its value; gated_steps,
		// which the daemon publishes at every boot with a credential holding no scope, needs none.
		// The project's registered controller writes its own project's default assignee and
		// proven-sessions setting without the scope (controllerRule); the default repository belongs
		// to the deployment, which the rule does not reach.
		Authorities: []authorityRule{
			{Where: authorityWhere{In: partBody, Name: "default_assignee"}, Scopes: settingsScope, Alternative: controllerRule},
			{Where: authorityWhere{In: partBody, Name: "default_repository"}, Scopes: settingsScope},
			{Where: authorityWhere{In: partBody, Name: "proven_sessions"}, Scopes: settingsScope, Alternative: controllerRule},
		},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal, assigneeNotSignedInRefusal,
			{Condition: apicode.DeploymentMemberScoped, Code: apicode.ProjectScopeDeployment},
		},
	}
})
