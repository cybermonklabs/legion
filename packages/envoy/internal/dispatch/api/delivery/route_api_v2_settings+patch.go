package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/settings", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "settings", Kind: routing.KindSingleton, Scope: routing.ScopeDeployment,
		Description: "Change the settings of this Dispatch. The body holds merge_bot alone: {\"<owner/name>\": {\"stopped\": true or false, " +
			"\"reason\": \"...\"}} for each repository it changes, named in any case. stopped true stops the merge bot's landings in the " +
			"repository and false resumes them; reason says why, 1 to 500 characters, both ways. The bot reads the stop before each " +
			"merge-bot success that it posts and each merge call that it sends, so a landing under way stops before its next merge call; " +
			"a merge already sent finishes, and the stagings stay. The write waits for a post or a merge call that the bot has in flight " +
			"in a repository it changes, a minute at most, so once it answers the bot sends nothing more there. The changes are made in " +
			"one transaction, each as the caller, and a change to the state that stands changes and records nothing. Any person may " +
			"stop or resume the landings: a person's sign-in or personal token, or the owner proxy's session token, which acts for a " +
			"person; a credential that acts for no person is refused, and so is a " +
			"restricted member. A repository that the merge window does not serve in this Dispatch, a key that is no owner/name, two " +
			"keys of one repository, a missing stopped and a missing or empty reason are 400 INVALID_INPUT, and a longer reason 400 " +
			"CAP_EXCEEDED; each writes nothing. Answers 200 with the settings' merge_bot as GET /api/v2/settings?include=merge_bot " +
			"answers it. 404 FEATURE_OFF where this Dispatch holds no merge bot records.",
		Handler: (&Server{Server: s}).patchSettings,
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: settingsChangeInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: settingsAnswer{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
