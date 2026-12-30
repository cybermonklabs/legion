package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/merge-bot/shadow", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsRepositoryReferences, store.OwnerReadsMergeBatches},
		Sight:      core.SightOpenOnlyForAPI,
		Resource:   "shadow", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "The merge bot's print-only report for repo (owner/name) on day (YYYY-MM-DD, UTC), beside GitHub's merge-group runs. " +
			"The report includes the day's recorded groups, queue reads and outcomes of pull-request heads, oldest first. " +
			"Each group records the fixed maximum size N for its pass from DISPATCH_MERGE_BOT_GROUP_SIZES. " +
			"Runs are merge-group runs of .github/workflows/ci.yaml created on the day, oldest first, read from GitHub on every call. " +
			"Each run's members come from the first queue read that holds its merge group and whose entry positions neither repeat nor skip, on that day or a neighbouring day. " +
			"Without such a read, membership is null and unknown. Each member includes its recorded outcome. " +
			"The compared proposal is the newest eligible judgement at or before the earliest current queue entry of the run's members. " +
			"An entry begins at the first holding read after the latest complete queue read that lacks that member's number at its head. " +
			"The database time of the membership read bounds the entry lookup. " +
			"A read containing an unnamed entry proves no absence, so it neither ends a previous entry nor breaks the current one. " +
			"A head that leaves and re-enters uses its later entry. Without entry evidence, no bot group is compared. " +
			"The proposal must follow the end of that member's previous entry, the first absent read after its last prior holding read. " +
			"Ties use the later previous-entry end. Without a previous entry, retained groups have no lower time bound. " +
			"Ordinary absent reads before an entry are not removals. Groups leaving any run member out as fact_not_read/queue are skipped. " +
			"Without an eligible proposal inside that entry, no bot group is compared and the verdict remains not_tested. " +
			"A member's entry is ambiguous if an unnamed read in its span does not positively name that member at its head. " +
			"The span runs from its previous removal, or retention's start, through members_read_at. Any ambiguous member means no compared bot group. " +
			"The proposal stays not_tested, with unknown/fact_not_read and 'queue read unnamed'. Positive member evidence remains valid beside an unrelated unnamed entry. " +
			"A failed run's cause comes from its run-cause record for that run, attempt and merge-group commit, not from member outcomes. " +
			"A missing record or unknown verdict leaves the cause unknown. " +
			"The proposal inherits a verdict only when its base commit, ordered member numbers and heads match the run's group. Otherwise it is not_tested. " +
			"Outcomes are read through six hours after the day, for runs that end after midnight. " +
			"bot_runs lists ci.yaml push and workflow_dispatch runs on automation/merge-bot/ branches created on the day. " +
			"failures lists only no_group, no_run, memberships_unknown, bot_ran_ci, stage_day or day_not_over. " +
			"diagnostics separately lists groups_not_tested or no_known_cause, with fixed codes and explanations. They do not fail the day. " +
			"A completed UTC day stands when it has a recorded group with members, a merge-group run with fully known nonempty membership, no CI run on the bot's staging branches, and no recorded stage or land group (stage_day). " +
			"Only lands, leaves, splits or runs_again counts as a compared outcome. Unknown facts and a recorded day never imply agreement. " +
			"A recorded group or queue read that lists a pull request the caller cannot read counts as not recorded, and an outcome of such a pull request is omitted. " +
			"For a caller who does not see every project, bot_runs includes only runs whose repository and ref name a readable stored push and staging; runs includes only merge groups whose head a readable queue read names. Other runs are omitted before their other stored facts are read. " +
			"Failures and diagnostics describe only the retained rows. In a readable outcome, group_id is null where its group is hidden or missing; group_sha and run are null where no readable queue read names that commit. The outcome, its kind and its time remain. " +
			"An outcome's test stays, without the keys of issues that the caller cannot read. A caller who does not see every project is given a cause's tests empty, also where they are recorded. That caller is given the check and the fact of a left-out row only where a record says which pull requests they name. " +
			"A malformed repo or day returns 400 INVALID_REPOSITORY or INVALID_QUERY. " +
			"Missing merge bot records return 404 FEATURE_OFF. Otherwise a repository outside the configured merge window returns 404 NOT_FOUND. " +
			"Missing App configuration returns 503 GITHUB_APP_UNCONFIGURED. A failed or incomplete GitHub listing returns 502 GITHUB_UNREADABLE. " +
			"This route reads GitHub but creates no branch, starts no CI run, and enqueues or merges no pull request.",
		Handler: (&server{Server: s}).getMergeBotShadow,
		Query:   mergeBotDayQuery{},
		Shape:   core.RouteShape{Status: http.StatusOK, Response: mergeBotShadowV2{}, Also: mergeBotShadowAnswers},
		Refusals: append(slices.Clone(mergeBotDayRefusals), core.GitHubAppKeyMissingRefusal, core.GitHubReadFailedRefusal,
			apicode.Refusal{Condition: apicode.MergeBotRepositoryUnserved, Code: apicode.NotFound}),
	}
})
