package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/projects/{key}", Auth: authAny, Versions: onlyV2,
		Description: "Change a project, a " +
			"bearer naming its session in actor; a patch naming default_assignee or proven_sessions false is written " +
			"as the person the credential acts for instead, with the session that credential proved or the session " +
			"query parameter names, and its actor is ignored. default_assignee moves " + projectDefaultAssigneeText + " to another " +
			"person, the email of a person who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise), and appends " +
			"settings.project_default_assignee.updated naming the people; a body naming default_assignee at all, null " +
			"included, needs the person scope (403 OAUTH_SCOPE_REQUIRED otherwise), and since a project always names a " +
			"person, the default cannot be cleared (null leaves it as it stands). gated_steps publishes the " +
			"design-gate steps the Legion deployment that serves the project gates, a list of decisions, criteria and " +
			"spec in the order it gates them or [] for none, which needs no scope: the deployment's daemon writes it at " +
			"every boot. default_repository sets " + projectDefaultRepositoryText + ": \"owner/name\" sets it, read " +
			"lowercase with one trailing .git trimmed and stored under its new name where the repository was renamed, " +
			"and null clears it. The default " +
			"belongs to the deployment and needs no scope, so a credential scoped to one project is refused it (403 " +
			"PROJECT_SCOPE_DEPLOYMENT), the project this path names included. proven_sessions turns the project's " +
			"proven-sessions setting on (true) or off (false): with it on, a role-holder publication passes only on " +
			"a credential that proves legion-daemon:<project>, or legion-daemon:<P> of another project's daemon on a " +
			"broker token that names P (403 ROLE_HOLDER_NOT_PROVEN otherwise), a result recorded on an issue of the " +
			"project stores the role its session holds only on a credential that proves that session, and a parent's " +
			"architect files a child with no priority under a P0 issue of the project without the p0 scope only on a " +
			"credential that proves its session. A new project's setting is off. Enable the setting during rollout " +
			"only after the daemon and pods use their own tokens. A shared token cannot prove a session. Premature " +
			"enablement therefore blocks role-holder publications from the shared token, lets no architect on the " +
			"shared token file a child with no priority under a P0 parent, and stores every result recorded on the " +
			"shared token with no role, until a person disables the setting. Refused writes change no stored data. " +
			"Turning it on makes a check stronger, so any credential that may write " +
			"the project's issues turns it on and it needs no scope, a token scoped to another project included; a " +
			"token scoped to one project gets 403 PROJECT_SCOPE for a project that does not exist and for a private " +
			"project that it does not name. Turning it off weakens " +
			"the check, so proven_sessions false needs the person scope (403 OAUTH_SCOPE_REQUIRED otherwise), and its " +
			"event names the person. A list, a default repository or a setting the project already holds changes " +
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
		Authorities: []authorityRule{
			{Where: authorityWhere{In: partBody, Name: "default_assignee"}, Scopes: v2PersonScope},
			{Where: authorityWhere{In: partBody, Name: "proven_sessions"}, Value: "false", Scopes: v2PersonScope},
		},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, projectInputRefusal, assigneeNotSignedInRefusal,
			{Condition: apicode.DeploymentMemberScoped, Code: apicode.ProjectScopeDeployment},
		},
	}
})
