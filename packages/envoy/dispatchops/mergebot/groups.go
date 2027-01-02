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

// GroupPaging pages a day's groups in the order Dispatch judged them in.
var GroupPaging = resource.PagedBy(keyset.Order{Name: "judgement", Fixed: true, Columns: []keyset.Column{
	{SQL: "judgement", Type: keyset.Integer}, {SQL: "pass_at", Type: keyset.Time}, {SQL: "id", Type: keyset.UUID},
}})

var Groups = routing.Declare(Operations, routing.Operation[GroupsInput, GroupsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/groups",
		Description: "The groups the merge bot chose for repo (owner/name, read in lower case) on day (YYYY-MM-DD, UTC), oldest first. " +
			"Each group gives its id, pass time, base, ordered members and delivery ranks. " +
			"Its fixed maximum size N comes from DISPATCH_MERGE_BOT_GROUP_SIZES at that pass. " +
			"Each group also gives its mode, its judgement (the order Dispatch judged the day's groups in) and each omitted pull request's judged head, delivery rank and reason code. " +
			"A reason can name the check, lower pull request or unread fact. " +
			"A pull request that an issue of a project the caller cannot see holds or links, or that names one in its title, branch or a rank that a group of the day records, keeps its number, head and reason: its rank says only whether it has an issue, and its check is empty. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY. A day that is not a date returns 400 INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"A UTC day wholly before the retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT. " +
			"A Dispatch with no merge bot records returns 404 FEATURE_OFF. " +
			"This route reads stored groups and makes no GitHub request.",
	},
	Policy: recordList("groups", GroupPaging, routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.MergeBotCheck}},
		Refusals: []apicode.Refusal{valueInvalid, repositoryInvalid, dayInvalid, unconfigured, dayNotKept},
	}),
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}, {Status: http.StatusGone}}},
})

type GroupsInput struct {
	DayInput
	resource.TokenPage
}

type GroupsAnswer struct {
	Body dispatchwire.List[wire.MergeBotGroupV2]
}
