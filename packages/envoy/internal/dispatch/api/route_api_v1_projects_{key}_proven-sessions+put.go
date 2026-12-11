package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPut,
	Pattern: "/api/v1/projects/{key}/proven-sessions",
	Auth:    authAny,
	Description: "Turn on the project's proven-sessions setting. With it on, an architect's write of an issue's spec or Verification document passes only on a credential that proves the architect's session. A role-holder publication then passes only on a credential that proves legion-daemon:<project>, or legion-daemon:<P> of another project's daemon on a broker token that names P. A result recorded on an issue of the project then stores the role its session holds only on a credential that proves that session, and no role on any other. Any credential that may write the project's issues may turn it on, and the route declares no OAuth scope. A bearer names its session in actor. A token scoped to another project turns it on, as the shared token does. A token scoped to one project gets 403 PROJECT_SCOPE for a project that does not exist and for a private project that it does not name. Any other caller gets 404 PROJECT_NOT_FOUND for a project that does not exist. A PUT on a project that has the setting on changes nothing and appends no event. A change appends project.updated, which names its writer. The answer is the project as GET /api/v1/projects lists it. The command bar offers this write as a row of a plan (dispatch_project_update with proven_sessions on), which waits for the person in every mode, and its undo sends the DELETE. The command bar's undo of a change that turned the setting off makes this write conditional by an in-process condition on the request's context, never a body member: the project must hold the setting off, as that change left it, and no project.updated event after that change may have changed it, else 409 PROJECT_CHANGED, nothing written (500 GOING_CONDITION_MISSING for such a write back carrying no condition). Only the project's roll-out issue turns it on, once the project's daemon and pods write with their own tokens. Before that, it stops every architect write and every role-holder publication on the shared token, and stores every result recorded on the shared token with no role, until a person turns it off." +
		" PUT turns on projects.proven_sessions. A new project has the setting off. With this setting on, a " +
		"session that edits a Legion issue's spec or Verification document as its architect must prove that " +
		"session with its broker token. The daemon also needs a broker token that proves its session to close " +
		"or reopen a Legion issue, or take it out of Legion. Without proof, these writes return 403 " +
		"DOCUMENT_WRITER_NOT_ARCHITECT. A project with proven sessions enabled accepts a role-holder " +
		"publication from a broker token that proves legion-daemon:<project>. Another project's daemon can " +
		"publish with a token that proves its session and names its own project. A publication without the " +
		"required proof returns 403 ROLE_HOLDER_NOT_PROVEN. Any credential that can write the project's " +
		"issues can turn this setting on. This includes the daemon's own project-scoped token. PUT requires " +
		"no OAuth scope. A bearer request can identify its session in actor. A project-scoped credential " +
		"receives the same 403 PROJECT_SCOPE for an unknown project and for a private project it does not " +
		"name. The project.updated payload is the project row after the change. Use dispatch project-update " +
		"--project <KEY> --proven-sessions on for PUT or --proven-sessions off for DELETE. " +
		"Turn this setting on during the project's rollout after its daemon and pods " +
		"use their own tokens. A shared token cannot prove a session. Enabling the check before those tokens " +
		"are ready blocks architect writes and role-holder publications from the shared token until a person " +
		"turns the setting off. The refused writes do not change stored data.",
	Handler:    (*server).putProjectProvenSessions,
	Successor:  successorIs(http.MethodPatch, "/projects/{key}"),
	WriteClass: scopeProject,
	// The answer is the project as GET /api/v1/projects lists it (project_proven_sessions.go). A
	// bearer names its session in actor, which a caller may leave out.
	Shape: routeShape{
		Status: http.StatusOK, Response: model.Project{}, Request: actorInput{}, OptionalRequest: true,
	},
})
