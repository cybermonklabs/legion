package mergebot

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// JournalPaging pages a day's rows of the merge journal.
var JournalPaging = resource.PagedBy(keyset.Order{Name: "day", Fixed: true, Columns: []keyset.Column{
	{SQL: "intended_at", Type: keyset.Time}, {SQL: "id", Type: keyset.Integer},
}})

var Journal = routing.Declare(Operations, routing.Operation[JournalInput, JournalAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/journal",
		Description: "The merge bot's merge journal for repo and UTC day: one entry per journal row the bot wrote, posted, confirmed, refused or posted the failure of that day, or a layer of which landed that day, and per unit row open at that day's start (written before it, and neither confirmed nor its failure posted before it), oldest written first. " +
			"A unit row is thus in the answer of every day from its write to its confirmation or failure post. " +
			"A row is one unit the bot lands: a pull request, or a GitHub stack's unit, whose layers lists each layer bottom first (one for a pull request) with its number, its head (the head its staging tested), its commit (the squash commit its merge made on the base branch) and its landed_at (when it merged: GitHub's merged_at, or the committer date of the squash commit the bot's own merge call made, which GitHub sets when it makes that commit, up to a second before the pull request's merged_at). commit is empty and landed_at null until the bot records the layer's merge, as it confirms the row or posts its failure, also for a layer GitHub already merged. " +
			"A row the bot wrote by the day GitHub merged a layer is in that day's answer, as a row written that day or open at its start; a row the bot wrote later, finding the merge done, is in it once the bot records the layer's landed_at. " +
			"The first layer's commit has main_before as its parent, each later layer's the layer below's. id is the row's id, the same on every day's answer that lists the row. staging is the staging whose tested tree the unit lands. main_before is the commit main stood at when the bot read it before posting merge-bot success on the unit's heads. intended_at is when the bot wrote the row, before that post; posted_at when the success went out, null before; confirmed_at when every layer's merge was confirmed, null before. action is the last step the row records: merge (written, nothing posted yet), success_posted (the success went out; a confirmed merge the bot's own call answered), failure_posted (merge-bot failure went out on each layer's head that did not merge), found_done (a confirmed merge the bot found done as its own, with no answer of its own call), or drained (a row with an empty staging and no layer, written after the last pending merge call settled and no standing success remains on an unmerged head). " +
			"drain_id is the id named in the bot's mode, drain:<id>. " +
			"It is included only on a drained row when drain_ids=true. " +
			"For a rollback, the repository's newest row (its greatest id) must be a drained row with the rollback's fresh drain id and an intended_at at or after the start of that drain. " +
			RefusedKindSentence() +
			" refused_at is when the bot first recorded the refusal, and failure_posted_at when it first recorded merge-bot failure posted on each head that did not merge; each is null where the row records none. " +
			"A refusal, a failure or a landing recorded by a release before these fields answers null for its time, also after this release records the same refusal again; a refusal such a release recorded after the migration that added refused_kind answers refused_kind empty beside its refused_reason until this release records the same refusal again. " +
			"A malformed repo or day returns 400 INVALID_REPOSITORY or INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"A Dispatch without merge bot records returns 404 FEATURE_OFF.",
	},
	Policy: recordList("journal", JournalPaging, routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.MergeBotCheck}},
		Refusals: []apicode.Refusal{valueInvalid, repositoryInvalid, dayInvalid, unconfigured},
	}),
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
})

type JournalInput struct {
	DayInput
	resource.TokenPage
	DrainIDs bool `query:"drain_ids" doc:"Whether a drained row names the drain it ended."`
}

type JournalAnswer struct {
	Body dispatchwire.List[wire.MergeBotJournalEntryV2]
}

// RefusedKindSentence says what each kind of refusal in the journal means.
func RefusedKindSentence() string {
	kinds := make([]string, len(wire.Refusals))
	for i, refusal := range wire.Refusals {
		kinds[i] = refusal.Kind + " (" + refusal.Meaning + ")"
	}
	named := kinds[len(kinds)-1]
	if len(kinds) > 1 {
		named = strings.Join(kinds[:len(kinds)-1], ", ") + " or " + named
	}
	return "refused_kind is the kind of the row's refusal, empty for none: " + named + "; refused_reason is the refusal's words, empty for none, and a fixed sentence where the viewer cannot see a layer's pull request."
}
