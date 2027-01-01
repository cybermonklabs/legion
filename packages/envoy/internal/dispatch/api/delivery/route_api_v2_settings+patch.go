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
			"repository and false resumes them; reason says why, 1 to 500 characters, both ways. While a stop stands, the bot sends no new " +
			"merge call and posts no new merge-bot success there. It reads the stop right before each of them, so a landing under way " +
			"stops before its next merge call; a merge call already sent is not taken back, a merge-bot failure that takes a success back " +
			"is still posted, and the stagings stay. The changes are made in one transaction, each as the caller, after any other change " +
			"of the same repositories that is under way; a change to the state that stands changes and records nothing. Where a stop " +
			"stands after the change, the answer waits, after the commit, until no merge call or success post that the bot began in the " +
			"repository before the stop can still begin: until each such send has returned, and where one does not return, about 65 " +
			"seconds after the commit. Once a 200 answers, the bot begins neither there while the stop stands. Where the request ends " +
			"before that, the stop stands all the same, and the answer is 503 MERGE_BOT_STOP_UNCONFIRMED. After it, or after an error or " +
			"a timeout, read GET /api/v2/settings?include=merge_bot: 65 seconds after a read that shows the stop, no send that the bot " +
			"began before it can begin; or send the stop again, which changes nothing and waits again. Any person may stop or resume the " +
			"landings: a person's sign-in or personal token, or the owner proxy's session token, which acts for a person; a credential " +
			"that acts for no person is refused, and so is a restricted member. A repository that the merge window does not serve in " +
			"this Dispatch, a key that is no owner/name, two keys of one repository, a missing stopped and a missing or empty reason are " +
			"400 INVALID_INPUT, and a longer reason 400 CAP_EXCEEDED; each writes nothing. Answers 200 with merge_bot holding each " +
			"repository that the body names, as this change left it; a later change can replace it, and GET " +
			"/api/v2/settings?include=merge_bot reads the state that stands. 404 FEATURE_OFF where this Dispatch holds no merge bot records.",
		Handler: (&Server{Server: s}).patchSettings,
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: settingsChangeInput{}},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: settingsAnswer{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ValueInvalidRefusal, core.ValuePastBoundRefusal,
			{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff},
			{Condition: apicode.MergeBotStopWaitEnded, Code: apicode.MergeBotStopUnconfirmed},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
