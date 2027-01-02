// Package mergebot declares the reads of the merge bot's records that Dispatch answers to Legion's own
// programs. Package delivery of internal/dispatch/api holds the handlers (MergeBotOperations), and package
// mergebotstore the statements.
package mergebot

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("merge-bot", routing.Policy{
	Versions: routing.OnlyInternal,
	Kind:     routing.KindReport,
})

var (
	signedIn  = routing.Caller{Kind: routing.CallerSignedIn}
	noHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
)

// ShadowReport says what the shadow report holds, at each address that answers it.
const ShadowReport = "The merge bot's print-only report for repo (owner/name) on day (YYYY-MM-DD, UTC), beside GitHub's merge-group runs. " +
	"The report includes the day's recorded groups, queue reads and outcomes of pull-request heads, oldest first. " +
	"Each group records the fixed maximum size N for its pass from DISPATCH_MERGE_BOT_GROUP_SIZES. " +
	"A pull request that an issue of a project the caller cannot see holds or links, or that names one in its title, branch or rank, keeps its number, head and verdict: its rank says only whether it has an issue, and its check is empty. To a caller who does not see every project, each outcome's test is null and each run's tests are empty, because no record proves that a run's batch held only what the caller sees. " +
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
	"bot_runs lists ci.yaml push and workflow_dispatch runs on automation/merge-bot/ branches created on the day, and leaves head_branch empty for a caller who does not see every project where the branch is not one that the merge bot names. " +
	"failures lists only no_group, no_run, memberships_unknown, bot_ran_ci, stage_day or day_not_over. " +
	"diagnostics separately lists groups_not_tested or no_known_cause, with fixed codes and explanations. They do not fail the day. " +
	"A completed UTC day stands when it has a recorded group with members, a merge-group run with fully known nonempty membership, no CI run on the bot's staging branches, and no recorded stage or land group (stage_day). " +
	"Only lands, leaves, splits or runs_again counts as a compared outcome. Unknown facts and a recorded day never imply agreement. " +
	"A malformed repo or day returns 400 INVALID_REPOSITORY or INVALID_QUERY. " +
	"Missing merge bot records return 404 FEATURE_OFF. Otherwise a repository outside the configured merge window returns 404 NOT_FOUND. " +
	"A UTC day wholly before the retention cutoff returns 410 MERGE_BOT_DAY_NOT_KEPT. " +
	"Missing App configuration returns 503 GITHUB_APP_UNCONFIGURED. A failed or incomplete GitHub listing returns 502 GITHUB_UNREADABLE. " +
	"This route reads GitHub but creates no branch, starts no CI run, and enqueues or merges no pull request."

var Shadow = routing.Declare(Operations, routing.Operation[DayInput, ShadowAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/merge-bot/shadow",
		Description: ShadowReport + " A request without repo or day, or with one of them twice, returns 400 INVALID_INPUT.",
	},
	Policy: routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.DispatchCommand}},
		Resource: "shadow",
		Refusals: []apicode.Refusal{
			keyUndeclared, valueInvalid, repositoryInvalid, dayInvalid, unconfigured, dayNotKept,
			{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
			{Condition: apicode.MergeBotRepositoryUnserved, Code: apicode.NotFound},
		},
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{
		{Status: http.StatusNotFound}, {Status: http.StatusGone}, {Status: http.StatusBadGateway}, {Status: http.StatusServiceUnavailable},
	}},
})

var (
	keyUndeclared     = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	valueInvalid      = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	repositoryInvalid = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	dayInvalid        = apicode.Refusal{Condition: apicode.MergeBotDayInvalid, Code: apicode.InvalidQuery}
	unconfigured      = apicode.Refusal{Condition: apicode.MergeBotUnconfigured, Code: apicode.FeatureOff}
	dayNotKept        = apicode.Refusal{Condition: apicode.MergeBotDayBeforeRetention, Code: apicode.MergeBotDayNotKept}
)

func recordList(name string, paging resource.Paging, policy routing.Policy) routing.Policy {
	policy.Resource, policy.Kind, policy.Key = name, routing.KindCollection, "{id}"
	policy.List, policy.Orders = resource.Bounds, paging.Orders()
	policy.Refusals = slices.Concat(resource.ListRefusals, paging.Refusals(), policy.Refusals)
	return policy
}

type DayInput struct {
	routing.Chain
	Repo string `query:"repo" required:"true" doc:"The repository as owner/name, read in lower case."`
	Day  string `query:"day" required:"true" doc:"A UTC date, as YYYY-MM-DD."`
}

type ShadowAnswer struct{ Body wire.MergeBotShadowV2 }
