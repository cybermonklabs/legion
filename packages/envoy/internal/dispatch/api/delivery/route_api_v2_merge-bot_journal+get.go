package delivery

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/journal", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Resource: "journal", Kind: routing.KindReport, Read: core.ReadNoHistory,
		Description: "The merge bot's merge journal for repo and UTC day: one entry per journal row the bot wrote, posted, confirmed, refused or posted the failure of that day, or a layer of which landed that day, and per unit row open at that day's start (written before it, and neither confirmed nor its failure posted before it), oldest written first. A unit row is thus in the answer of every day from its write to its confirmation or failure post. A row is one unit the bot lands: a pull request, or a GitHub stack's unit, whose layers lists each layer bottom first (one for a pull request) with its number, its head (the head its staging tested), its commit (the squash commit its merge made on the base branch) and its landed_at (when it merged: GitHub's merged_at, or the committer date of the squash commit the bot's own merge call made, which GitHub sets when it makes that commit, up to a second before the pull request's merged_at). commit is empty and landed_at null until the bot records the layer's merge, as it confirms the row or posts its failure, also for a layer GitHub already merged. A row the bot wrote by the day GitHub merged a layer is in that day's answer, as a row written that day or open at its start; a row the bot wrote later, finding the merge done, is in it once the bot records the layer's landed_at. The first layer's commit has main_before as its parent, each later layer's the layer below's. id is the row's id, the same on every day's answer that lists the row. staging is the staging whose tested tree the unit lands. main_before is the commit main stood at when the bot read it before posting merge-bot success on the unit's heads. intended_at is when the bot wrote the row, before that post; posted_at when the success went out, null before; confirmed_at when every layer's merge was confirmed, null before. action is the last step the row records: merge (written, nothing posted yet), success_posted (the success went out; a confirmed merge the bot's own call answered), failure_posted (merge-bot failure went out on each layer's head that did not merge), found_done (a confirmed merge the bot found done as its own, with no answer of its own call), or drained (a row with an empty staging and no layer, written after the last pending merge call settled and no standing success remains on an unmerged head). " +
			"drain_id is the id named in the bot's mode, drain:<id>. It is included only on a drained row when drain_ids=true. For a rollback, the repository's newest row (its greatest id) must be a drained row with the rollback's fresh drain id and an intended_at at or after the start of that drain. " +
			mergeBotRefusedKindSentence() +
			" refused_at is when the bot first recorded the refusal, and failure_posted_at when it first recorded merge-bot failure posted on each head that did not merge; each is null where the row records none. A refusal, a failure or a landing recorded by a release before these fields answers null for its time, also after this release records the same refusal again; a refusal such a release recorded after the migration that added refused_kind answers refused_kind empty beside its refused_reason until this release records the same refusal again. " +
			"stop_refused_call is true where an operator's stop of the merge bot in repo kept the bot from sending the row's merge call; a row makes at most one merge call, so the merge of such a row does not reach GitHub. It is left out on every other row, also on each row that a release before the operator stop wrote. No row that day returns an empty entries list. A Dispatch without merge bot records returns 404 FEATURE_OFF.",
		Handler:  (&Server{Server: s}).getMergeBotJournal,
		Query:    mergeBotJournalQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: mergeBotJournalV2{}, Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: mergeBotDayRefusals,
	}
})
