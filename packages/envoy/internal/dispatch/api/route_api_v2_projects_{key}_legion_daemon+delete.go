package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Caller: callerRule{Kind: callerSettings},
		Sight: sightProjectSettings,
		Description: "Stop reading this project's Legion daemon; what was already read stays. A bearer whose credential proves no session names its session in actor. A person or session-bound caller keeps the identity the credential proved. A session-bound caller may send an empty body or an actor matching that session; other bodies are ignored and logged. 404 NOT_FOUND when the project names none, 400 INVALID_PROJECT for a key that is not a project key and 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This setting belongs to the deployment. A project-scoped credential gets 403 " +
			"PROJECT_SCOPE_DEPLOYMENT, even for the named project. This write appends no event. Needs the " +
			"settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Handler:     s.deleteLegionSetting,
		GoingExempt: goingWriteNoToolYet,
		Refusals: slices.Concat(handlerJSONBodyRefusals, []apicode.Refusal{
			pathProjectMalformedRefusal, projectMissingRefusal, legionDaemonUnsetRefusal, bearerNamesNoSessionRefusal,
		}),
		Body:       requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:      routeShape{Status: http.StatusNoContent},
		Scope:      scopeDeployment,
		OfINFRA979: true,
	}
})
