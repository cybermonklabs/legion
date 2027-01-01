package legion

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/projects/{key}/legion/daemon", Caller: routing.Caller{Kind: routing.CallerSettings},
		Sight: routing.SightProjectSettings,
		Description: "Stop reading this project's Legion daemon; what was already read stays. A bearer whose credential proves no session names its session in actor. A person or session-bound caller keeps the identity the credential proved. A session-bound caller may send an empty body or an actor matching that session; other bodies are ignored and logged. 404 NOT_FOUND when the project names none, 400 INVALID_PROJECT for a key that is not a project key and 404 PROJECT_NOT_FOUND for a project that does not exist." +
			" This setting belongs to the deployment. A project-scoped credential gets 403 " +
			"PROJECT_SCOPE_DEPLOYMENT, even for the named project. This write appends no event. Needs the " +
			"settings scope, as every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise).",
		Going:   goingapi.Declared{Row: "Stop reading the Legion daemon of", Example: "stop reading the Legion daemon of WEB"},
		Handler: (&Server{Server: s}).DeleteLegionSetting,
		Refusals: slices.Concat(core.HandlerJSONBodyRefusals, []apicode.Refusal{
			pathProjectMalformedRefusal, core.ProjectMissingRefusal, legionDaemonUnsetRefusal, core.BearerNamesNoSessionRefusal,
		}),
		Body:      routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape:     core.RouteShape{Status: http.StatusNoContent},
		Scope:     routing.ScopeDeployment,
		Undecoded: true,
	}
})
