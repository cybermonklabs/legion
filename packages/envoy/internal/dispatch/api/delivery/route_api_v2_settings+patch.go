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
			"a merge call already sent is not taken back, a merge-bot failure that takes a success back is still posted, and the stagings " +
			"stay. Where a stop stands after the change, the answer waits, after the commit, for each post or merge call that the bot " +
			"began in the repository before it, until the send returns or its deadline passes, 65 seconds at most, so once a 200 answers, " +
			"the bot begins no success post and no merge call there while the stop stands. Where that wait fails, the stop stands all the " +
			"same: after an error or a timeout, read GET /api/v2/settings?include=merge_bot. The changes are made in " +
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
