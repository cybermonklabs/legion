package mergebot

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var FirstReadiness = routing.Declare(Operations, routing.Operation[FirstReadinessInput, FirstReadinessAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/first-readiness",
		Description: "The merge bot's record of first readiness in repo (owner/name) for numbers, a comma-separated list of 1 to 100 pull request numbers. Both keys are required. " +
			"Items holds one row for each of those pull requests with a record, in number order: the first ready and first unread times and their source proposals, and the earliest delivery rank if it was read. " +
			"Ranks have the same visibility as group reads. A pull request whose first readiness expired has history_incomplete set. " +
			"Total is the number of items. Next is always null: every requested row is in this one answer. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. Numbers that do not give 1 to 100 positive numbers return 400 INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
	},
	Policy: routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.MergeBotCheck}},
		Resource: "first-readiness",
		Refusals: []apicode.Refusal{
			keyUndeclared, valueInvalid, repositoryInvalid, unconfigured,
			{Condition: apicode.MergeBotReadinessQueryInvalid, Code: apicode.InvalidQuery},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
})

type FirstReadinessInput struct {
	routing.Chain
	Repo    string `query:"repo" required:"true" doc:"The repository as owner/name, read in lower case."`
	Numbers string `query:"numbers" required:"true" doc:"1 to 100 pull request numbers, separated by commas."`
}

type FirstReadinessAnswer struct {
	Body wire.MergeBotFirstReadinessPageV2
}

var State = routing.Declare(Operations, routing.Operation[StateInput, StateAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/state",
		Description: "What the merge bot held in repo (owner/name) at at, an RFC 3339 time. Both keys are required. " +
			"first_group_at is the pass time of the repository's first group, kept after the retention prunes that group. " +
			"group_at is the last proposal at or before at, and active_stagings the stagings in progress at at. " +
			"Ranks have the same visibility as group reads. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. An at that is not an RFC 3339 time returns 400 INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"An at before the group retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF.",
	},
	Policy: routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.MergeBotCheck}},
		Resource: "state",
		Refusals: []apicode.Refusal{
			keyUndeclared, valueInvalid, repositoryInvalid, unconfigured,
			{Condition: apicode.MergeBotStateQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.MergeBotStateBeforeRetention, Code: apicode.MergeBotDayNotKept},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
})

type StateInput struct {
	routing.Chain
	Repo string `query:"repo" required:"true" doc:"The repository as owner/name, read in lower case."`
	At   string `query:"at" required:"true" doc:"An RFC 3339 time."`
}

type StateAnswer struct{ Body wire.MergeBotStateV2 }
