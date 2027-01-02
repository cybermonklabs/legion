package results

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Record stores one result of one check, or carries a pass to a later commit.
var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/results", DefaultStatus: http.StatusCreated, Description: recordText},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOwner,
		Owner: routing.OwnerKeys{In: routing.PartBody, Keys: []routing.OwnerKey{{Name: "issue", Of: routing.ProjectPathIssue}}},
		Scope: routing.ScopeOwner, OwnerRules: []ownerrule.Rule{ownerrule.JudgesChecks},
		KeptAnswer: routing.KeptCheck,
		DryRunKey:  "dry_run",
		Resource:   "results", Kind: routing.KindCollection, Key: "{id}",
		Refusals: slices.Concat(documentRefusals, []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput},
			{Condition: apicode.ResultCountsContradict, Code: apicode.ResultContradicts},
			{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
			{Condition: apicode.ResultCommitUnheld, Code: apicode.ResultCommitUnknown},
			{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
			{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
			{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
			{Condition: apicode.CheckReworded, Code: apicode.CheckContended},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
			{Condition: apicode.CarrySourceWithoutStandingPass, Code: apicode.CarrySourceHasNoPass},
			{Condition: apicode.CarryCommitsNotOnSamePullRequest, Code: apicode.CarrySourceNotInPullRequest},
			{Condition: apicode.CarryOfLiveCheck, Code: apicode.CheckCannotBeCarried},
			{Condition: apicode.CarryByItsImplementer, Code: apicode.CarryByImplementer},
		}),
	},
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusOK, Body: PreviewedResult{}}}},
})

const recordText = "Record one result of one check on an issue, which may be a check of the issue's own Verification document or of one above it. " +
	"The result stores the role that the writing session holds on the issue as the Legion daemon last published it, and role_notice says why it stores none. " +
	"The event result.recorded goes to the issue of the check. " +
	"A named CI job proves its own check, so a result of such a check is 409 CHECK_PROVED_BY_CI unless the job did not run at the commit. " +
	"The commit must be held by the repository of the check's issue, or by that of a pull request of the issue (400 RESULT_COMMIT_UNKNOWN); " +
	"where GitHub did not answer that, the request is 502 GITHUB_UNREADABLE, and can be sent again. " +
	"A closed issue takes only a result of an after_merge or default_branch check (409 ISSUE_CLOSED). " +
	"A pass needs a negative_control (400 NEGATIVE_CONTROL_REQUIRED). " +
	"A check that was reworded while the request waited is 409 CHECK_CONTENDED, and one whose words are not indexed yet 409 BLOCK_INDEX_OWED: nothing is recorded, so read the check and send the result again. " +
	"With carried_from the request carries the standing pass of an earlier commit to commit, for the reason given: both are heads, now or before, of one open or merged pull request of the issue (409 CARRY_SOURCE_NOT_IN_PULL_REQUEST), " +
	"and the earlier pass stands at the check's current words (409 CARRY_SOURCE_HAS_NO_PASS). Dispatch copies its run, surface and negative_control, and asks GitHub nothing. " +
	"A check of a live system is 409 CHECK_CANNOT_BE_CARRIED, and the session that delivered the earlier commit is refused with 409 CARRY_BY_IMPLEMENTER. " +
	"With dry_run=true nothing is stored and no event is sent: the answer is 200 with the line alone. A closed issue and a screenshot are judged only when a result is recorded."

// RecordInput is what a request to record a result sends.
type RecordInput struct {
	routing.Chain
	DryRun bool `query:"dry_run" doc:"true judges the result and answers its line, and stores nothing."`
	Body   NewResult
}

// NewResult is one result as its writer sends it: a measurement, or a pass carried from an earlier commit.
type NewResult struct {
	Issue           string       `json:"issue" required:"true" doc:"The issue that the result is recorded on."`
	Check           string       `json:"check" required:"true" doc:"The check: the id of its block, or its canonical reference where more than one document above the issue holds that id (409 CHECK_AMBIGUOUS). A reference to a version must hold the check's current words."`
	Commit          string       `json:"commit" required:"true" doc:"The commit that the result is for: 40 lowercase hex characters, or 64 for a SHA-256 repository."`
	Verdict         string       `json:"verdict" doc:"pass or fail. A carried pass can leave it out."`
	Surface         string       `json:"surface" doc:"What the check was run on."`
	Run             string       `json:"run" doc:"The command that was run."`
	RunBranch       string       `json:"run_branch" doc:"The branch that the run was on. A later result replaces only one of the same branch."`
	Observed        string       `json:"observed" doc:"What the run showed. The line carries its start, without the words that hold a part of a credential."`
	NegativeControl string       `json:"negative_control" doc:"What was broken on purpose, and how the check failed then."`
	Failed          int          `json:"failed" doc:"The number of failed cases. A pass has none."`
	Skipped         int          `json:"skipped" doc:"The number of skipped cases. A pass has none."`
	Excluded        int          `json:"excluded" doc:"The number of excluded cases. A pass has none."`
	Screenshots     []string     `json:"screenshots" doc:"The references of image documents of the issue, or of the issue of the check."`
	RequestID       string       `json:"request_id" doc:"The request that the attempt answered: step/<Legion step record id> or delivery/<delivery id>. attempt_id numbers the attempts of a request at a check among the results recorded on the same issue."`
	Ran             *bool        `json:"ran" doc:"false records an attempt that did not run. Its verdict is fail."`
	CarriedFrom     *string      `json:"carried_from" doc:"The earlier commit whose standing pass is carried to commit. It goes with check, commit, reason and screenshots alone."`
	Reason          string       `json:"reason" doc:"Goes with carried_from: one line of at most 300 characters that says why the pass still holds."`
	Actor           *model.Actor `json:"actor" doc:"The session that writes, for a caller whose credential proves none."`
}

// RecordOutput is the answer: 201 with the result that was stored, or 200 with the line of a dry run.
type RecordOutput struct {
	routing.JSONOf[RecordedResult]
	Status int
	Body   any
}

// RecordedResult is the result that a request stored.
type RecordedResult struct {
	Line       string       `json:"line" doc:"The result as one line of Markdown."`
	Result     ListedResult `json:"result"`
	RoleNotice string       `json:"role_notice,omitempty" doc:"Why the result of a session has no role."`
}

// PreviewedResult is what a dry run answers.
type PreviewedResult struct {
	Line string `json:"line" doc:"The line that the recorded result would have."`
}
