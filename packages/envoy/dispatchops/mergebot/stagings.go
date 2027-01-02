package mergebot

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// StagingPaging pages a day's stagings. Package mergebotstore reads as day.at the time that puts a staging
// s on the day.
var StagingPaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "day.at", Type: keyset.Time}, {SQL: "s.id", Type: keyset.UUID},
}})

var Stagings = routing.Declare(Operations, routing.Operation[StagingsInput, StagingsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/staging",
		Description: "The stagings of repo (owner/name) that started on day (YYYY-MM-DD, UTC), oldest first. " +
			"by=ended lists instead the stagings that ended on that day, whatever day they started, oldest ending first. " +
			"Each staging holds its later updates too: ordered historical members, verdicts, intended and sent pushes, workflow runs, cancellation counts, departures, failed-test evidence and comment links. " +
			"Unsent pushes have no sent_at or run URL. " +
			"Members do not assert current readiness, and readiness exclusions do not become historical departures. " +
			"Rank, test identifiers and comment links are redacted when an issue of a project the viewer cannot see holds or links the pull request, or its title, branch or rank names one, " +
			"and so are the retried tests, a push's retry targets, the cancelled work, and in the build run of each push and of each main run the result's reason, each Job's lost_reason, each stored object's name and each container's end message, when the staging holds such a pull request. " +
			"There a departure's test is empty too, unless its reason is own_failure, conflict or layer_below_left. " +
			"A viewer who does not see every project reads no test of a not_ready or check_not_proven departure. " +
			"A malformed repo or day returns 400 INVALID_REPOSITORY or INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"Missing merge bot records return 404 FEATURE_OFF. " +
			"The Legion full-suite publisher's credential reads only the stagings of cybermonklabs/legion by start; its read of another repository or by=ended is 403 READ_ONLY_TOKEN. " +
			"This read writes nothing to GitHub.",
	},
	Policy: recordList("staging", StagingPaging, routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal:       routing.InternalAddress{Programs: []routing.Program{routing.DispatchCommand, routing.MergeBotCheck}},
		PublisherReads: true,
		Refusals: []apicode.Refusal{
			valueInvalid, repositoryInvalid, dayInvalid, unconfigured,
			{Condition: apicode.LegionPublisherReadOutsideItsReceipts, Code: apicode.ReadOnlyToken},
		},
	}),
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
})

type StagingsInput struct {
	DayInput
	resource.TokenPage
	By string `query:"by" enum:"started,ended" default:"started" doc:"Which time of a staging puts it on the day."`
}

type StagingsAnswer struct {
	Body dispatchwire.List[wire.MergeBotStagingV2]
}
