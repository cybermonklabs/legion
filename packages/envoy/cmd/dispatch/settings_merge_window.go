package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	stagingWorkflow          = "ENVOY_MERGE_BOT_STAGING_WORKFLOW"
	stagingVerdict           = "ENVOY_MERGE_BOT_STAGING_VERDICT_JOB"
	stagingSingle            = "ENVOY_MERGE_BOT_STAGING_SINGLE_JOB"
	stagingSkippedJobs       = "ENVOY_MERGE_BOT_STAGING_SKIPPED_JOBS"
	stagingExempt            = "ENVOY_MERGE_BOT_STAGING_EXEMPT_JOB"
	stagingFailedTargetsStep = "ENVOY_MERGE_BOT_STAGING_FAILED_TARGETS_STEP"
	stagingBuildStep         = "ENVOY_MERGE_BOT_STAGING_BUILD_STEP"
	stagingMemoryCheckStep   = "ENVOY_MERGE_BOT_STAGING_MEMORY_CHECK_STEP"
	stagingSetupSteps        = "ENVOY_MERGE_BOT_STAGING_SETUP_STEPS"
	stagingSingleSetupSteps  = "ENVOY_MERGE_BOT_STAGING_SINGLE_SETUP_STEPS"
	ownCIWorkflow            = "ENVOY_MERGE_BOT_OWN_CI_WORKFLOW"
	ownCIJob                 = "ENVOY_MERGE_BOT_OWN_CI_JOB"
	ownCIBuildStep           = "ENVOY_MERGE_BOT_OWN_CI_BUILD_STEP"
)

var _ = declareSettingGroup(settingGroup{
	Order: 50,
	Settings: []setting{
		{Name: "DISPATCH_MERGE_WINDOW_REPOS", Required: "no",
			Description: "Comma-separated owner/name repositories whose merge-window facts Dispatch records and reconciles; empty turns the window off. Requires NATS; an invalid repository or DISPATCH_NATS_DISABLED=1 refuses startup."},
		{Name: "DISPATCH_MERGE_WINDOW_WORKER_URL", Required: "when DISPATCH_MERGE_WINDOW_REPOS is set",
			Description: "Base URL of the merge window's conflict worker (`cmd/merge-window`), an absolute http(s) URL. Required when DISPATCH_MERGE_WINDOW_REPOS names a repository. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", Default: "no repository has a queue cap", Required: "no",
			Description: "Comma-separated `owner/name=<cap>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each cap a whole number of at least 1. A cap applies only while the base branch's recorded required checks include `merge-window`; otherwise the effective cap is 0. While it applies, the merge window frees a pull request for entry into that repository's merge queue only while the queue holds fewer entries than its cap, ready ones first, the highest delivery rank first. A repository with no entry has no cap. Any other entry refuses startup, naming the setting and the entry. `merge-window-tail` and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` use the same conditional cap and plan no removal while the check is not required."},
		{Name: "DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", Default: "no repository has a running holder", Required: "no",
			Description: "Comma-separated `owner/name=<limit>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each limit a Go duration of at least 1m, such as `cybermonklabs/legion=90m`. A pull request of higher effective delivery rank whose only missing facts of readiness at its head wait for the CI of that head (a required check queued or running, a required check with no run yet while a check run of its App runs there, or a before_merge result whose answer there is not_completed) holds lower pull requests whose merge would add a conflict to it, until the first window pass after the limit from the head's first required-check start: Dispatch's own time of its first read, at that head, of a required check's run or status, or of a check run that counts as evidence for one. A new head starts a new limit; a run again at the same head starts none. Such a running holder is not ready, and the merge bot does not take it. A repository with no entry has no running holder. Values take effect at startup. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_MERGE_GROUP_CANCELS", Required: "no",
			Description: "Comma-separated `owner/name/workflow file` entries, such as `acme/widgets/ci.yaml`, naming the workflows whose merge-group runs the merge-group cancel acts on, with the cancel App of the `DISPATCH_CANCEL_APP_*` settings; empty turns the cancel off, and no cancel App client is built. Each repository is lowercased and checked as a `DISPATCH_MERGE_WINDOW_REPOS` entry is, each workflow is a file name ending `.yaml` or `.yml`, and a repeated entry is taken once. It is apart from the merge window: either runs without the other. Requires NATS, the three cancel App settings, and the primary GitHub App's key (the intake that records the events needs it); an invalid entry, DISPATCH_NATS_DISABLED=1 or a cancel App setting left unset refuses startup, and without the primary App's key the cancel stays off and its boot line says why."},
		{Name: "DISPATCH_MERGE_BOT_MODES", Default: "every repository's merge bot is off", Required: "no",
			Description: "Comma-separated `owner/name=<mode>` entries for DISPATCH_MERGE_WINDOW_REPOS. Repository names are trimmed, lowercased and unique. Modes are `off`, `print`, `stage`, `land` and `drain:<id>`. Each drain uses a fresh ID of 1 to 64 letters, digits, `.`, `_` or `-`. An omitted repository is off. A blank setting leaves every repository off. Print records changed proposals, queue outcomes and run causes without GitHub writes. Stage also builds and pushes staging refs and records the results of the repository's configured staging CI. Land also merges each passed group itself, with no merge queue, one unit at a time in the group's order. After it reads that the default branch is where its last merge left it, the bot posts merge-bot success on the unit's heads and at once squash-merges a pull request pinned to its tested head, or a GitHub stack through one asynchronous squash merge pinned to the top layer's tested head (only in a repository DISPATCH_MERGE_BOT_STACKS names). After the last merge the default branch's tree must be the tree the staging tested. Each head the bot posted success on and did not merge gets the check's failure, also after a restart. In drain mode the bot starts no staging, sends no new merge call and waits for pending calls to settle. It clears its successes on unmerged heads and keeps those on merged heads. It writes the drained row with the configured ID when those steps finish. A stack merge with no recorded request stays in doubt until every layer merged at its tested head or a recorded push proves the top moved after the possible send window. Before leaving drain, wait until no staging is in flight and the newest row of GET /api/v2/merge-bot/journal?drain_ids=true is the drained row written for this drain. Values take effect at startup. Invalid entries refuse startup and name this setting and the entry. Stage, land and drain require the GitHub App key at startup. Off and print start without it, with the merge window off."},
		{Name: "DISPATCH_MERGE_BOT_GROUP_SIZES", Required: "when a repository is in print, stage, drain or land mode",
			Description: "Comma-separated `owner/name=<N>` entries. Repository names are trimmed, lowercased, in DISPATCH_MERGE_WINDOW_REPOS and unique; N is a whole number from 1 through 2147483647, both included. Stage, drain and land require N at most 43, so a stack's unit, which takes a group to N plus half of N, stays within the staging worker's 64 members. Each print, stage, drain or land repository needs N. The bot takes ready pull requests in shared delivery-rank order: a plain one while the group then holds at most N, a GitHub stack's unit while it then holds at most N plus half of N, independent of GitHub's queue capacity or recorded outcomes. A blank setting is allowed only when every repository is off. Values take effect at startup. Any other entry refuses startup. A stage, drain or land size refusal names the setting and its allowed bound without echoing the value; other entry refusals name the setting and entry."},
		{Name: stagingWorkflow, Required: "when a merge bot repository is enabled",
			Description: "Workflow filename ending in `.yml` or `.yaml` under `.github/workflows`. Dispatch reads it for group pushes and historical group runs, including print mode."},
		{Name: stagingVerdict, Required: "when a repository is in stage, drain or land mode and the single job is not set",
			Description: "Exact display name of the job that reports the verdict of a workflow with multiple jobs."},
		{Name: stagingSingle, Required: "when a repository is in stage, drain or land mode and the verdict job is not set",
			Description: "Exact display name of the job that reports the verdict when it is the only job in the run, or when the run lists every skipped job with it."},
		{Name: stagingSkippedJobs, Required: "when a repository is in stage, drain or land mode and the single job is set",
			Description: "JSON array of exact display names of the jobs that a run may list beside the single job. Dispatch then takes the single job's verdict when it is alone, or when the run lists all of these jobs too, each completed as skipped, with no steps and at the same head. `[]` accepts the single job alone. A repeated name, or the name of the single or verdict job, refuses startup."},
		{Name: stagingExempt, Required: "no",
			Description: "Exact display name of a job exempt from ordinary job-level judgment and restart classification. It must complete and the workflow must still succeed."},
		{Name: stagingFailedTargetsStep, Required: "no",
			Description: "Exact step name whose failure the failed-target artifact of a multi-job run can explain."},
		{Name: stagingBuildStep, Required: "no",
			Description: "Exact work step name whose failure the sole job's build-event artifact can explain."},
		{Name: stagingMemoryCheckStep, Required: "no",
			Description: "Exact name of the step that checks the runner for out-of-memory kills. When it fails after the sole job's work step failed, the recorded reason names the memory check; without it, the reason says only that another step failed after the build."},
		{Name: stagingSetupSteps, Required: "no",
			Description: "JSON array of setup step names for multi-job runs. Without it Dispatch recognizes no named setup steps for these runs."},
		{Name: stagingSingleSetupSteps, Required: "no",
			Description: "JSON array of setup step names for single-job runs. Without it Dispatch recognizes no named setup steps for these runs."},
		{Name: ownCIWorkflow, Required: "when a merge bot repository is enabled",
			Description: "Workflow filename ending in `.yml` or `.yaml` under `.github/workflows` for a pull request's own CI. It is independent of the group workflow."},
		{Name: ownCIJob, Required: "when a merge bot repository is enabled",
			Description: "Exact display name of the pull request CI job. This is also the check name that Dispatch matches against GitHub's required checks."},
		{Name: ownCIBuildStep, Required: "when a merge bot repository is enabled",
			Description: "Exact work step name used to identify a timeout of the pull request CI job."},
		{Name: "DISPATCH_MERGE_BOT_STACKS", Default: "no repository's stack route is proven", Required: "no",
			Description: "Comma-separated `owner/name` entries, each trimmed, lowercased, one of DISPATCH_MERGE_WINDOW_REPOS and named once: the repositories whose stack route is proven, where, in a throwaway repository with the same rules, one asynchronous squash merge of a GitHub stack's top layer, made as land mode makes it, landed every layer of the stack as tested. Until a repository is named, land mode leaves every layer of a GitHub stack, its bottom layer included, out of its groups with the reason `stack_not_proven`, and takes the other pull requests as before; print and stage take stacks whatever this setting says. A blank setting names no repository. Values take effect at startup. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_MERGE_WINDOW_CI_GATE", Default: "no repository is gated", Required: "no",
			Description: "Comma-separated owner/name repositories, each one DISPATCH_MERGE_WINDOW_REPOS names, its name trimmed and compared without regard to case, and named once. In each, after every decision the merge window sets a pull request's `merge-window:held` label to match its verdict, also where another writer changed the label: held adds it, free and not judged remove it; a write GitHub refused, one that ended with no answer that tells whether it landed, or one a pass's 20-second label budget left over, is sent again by the next pass. It writes through the secrets broker's GITHUB_MERGE_WINDOW_LABEL profile, which a gated repository needs served at startup, and records each write (`GET /api/v2/merge-window/labels`). When a repository leaves the setting, Dispatch removes, through the same profile, the label of each open pull request whose last counted write (one GitHub took, or an add of unknown outcome) was its own add, and no other. Unset or blank gates no repository. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", Default: "no approval check: approval is a standing approving review in every repository", Required: "when DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID is set",
			Description: "Name of the approval check run. In a repository of DISPATCH_MERGE_WINDOW_REPOS whose rules require a check of this name, the merge window takes approval only from a run of it by the App DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID names, concluded `success` at the pull request's current head: an approving review, a run of the same name by another App or a run at an older head is none, and no approval carries across a merge of the base. In every other repository approval stays a standing approving review. A repository's cutover is the step at which its rules require the check, and nothing in Dispatch changes for it: the window reads the rules at each evaluation. Set with DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID or not at all; set alone, set to `merge-window`, the window's own check run, or set while DISPATCH_MERGE_WINDOW_REPOS names no repository, it refuses startup, naming the setting."},
		{Name: "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", Default: "no approval check: approval is a standing approving review in every repository", Required: "when DISPATCH_MERGE_WINDOW_APPROVAL_CHECK is set",
			Integer:     &integerRule{Min: 1, Max: mergewindow.MaxAppID, Expected: fmt.Sprintf("a GitHub App id from 1 to %d, the most GitHub's GraphQL Int holds", mergewindow.MaxAppID)},
			Description: "The GitHub App id, a positive whole number no greater than 2147483647 (GraphQL's `Int`, which the window's read of the check filters by), whose run of the DISPATCH_MERGE_WINDOW_APPROVAL_CHECK check is approval in a repository whose rules require that check; a run of the same name by another App is none. A repository's cutover is the step at which its rules require the check, and nothing in Dispatch changes for it. Set with DISPATCH_MERGE_WINDOW_APPROVAL_CHECK or not at all; set alone, set to anything but such a number, or set while DISPATCH_MERGE_WINDOW_REPOS names no repository, it refuses startup, naming the setting."},
		{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
			Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	},
})

var actionsWorkflowName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.ya?ml$`)

func readMergeBotActions(env settingValues, modes mergebot.Modes, problems *settingProblems) (mergebot.StagingConfig, mergebot.OwnCIConfig) {
	var enabled, stages bool
	for repo := range modes {
		enabled = enabled || modes.Of(repo) != mergebot.ModeOff
		stages = stages || modes.HeadChecksEnabled(repo)
	}
	text := func(name string, required bool) string {
		value := strings.TrimSpace(env.get(name))
		switch {
		case value == "" && required:
			problems.add(name, "required", fmt.Errorf("%s is required when a merge bot repository is enabled", name))
		case strings.ContainsFunc(value, unicode.IsControl):
			problems.invalid(name, fmt.Errorf("%s cannot contain control characters", name))
		}
		return value
	}
	workflow := func(name string) string {
		value := text(name, enabled)
		if value != "" && !actionsWorkflowName.MatchString(value) {
			problems.invalid(name, fmt.Errorf("%s must be a workflow filename ending in .yml or .yaml", name))
		}
		return value
	}
	nameList := func(name, kind string) []string {
		raw := strings.TrimSpace(env.get(name))
		if raw == "" {
			return nil
		}
		var names []string
		if json.Unmarshal([]byte(raw), &names) != nil || names == nil {
			problems.invalid(name, fmt.Errorf("%s must be a JSON array of %s names", name, kind))
			return nil
		}
		for _, entry := range names {
			if strings.TrimSpace(entry) == "" || strings.ContainsFunc(entry, unicode.IsControl) {
				problems.invalid(name, fmt.Errorf("%s must contain nonempty %s names without control characters", name, kind))
				return nil
			}
		}
		return names
	}
	staging := mergebot.StagingConfig{
		Workflow:   workflow(stagingWorkflow),
		VerdictJob: text(stagingVerdict, false), SingleJob: text(stagingSingle, false), ExemptJob: text(stagingExempt, false),
		FailedTargetsStep: text(stagingFailedTargetsStep, false), BuildStep: text(stagingBuildStep, false), MemoryCheckStep: text(stagingMemoryCheckStep, false),
		SkippedJobs: nameList(stagingSkippedJobs, "job"),
		SetupSteps:  nameList(stagingSetupSteps, "step"), SingleSetupSteps: nameList(stagingSingleSetupSteps, "step"),
	}
	if stages && staging.VerdictJob == "" && staging.SingleJob == "" {
		problems.group("required", errors.New("a staging repository needs a verdict job or a single job"), stagingVerdict, stagingSingle)
	}
	if stages && staging.SingleJob != "" && strings.TrimSpace(env.get(stagingSkippedJobs)) == "" {
		problems.add(stagingSkippedJobs, "required", fmt.Errorf("%s is required when a staging repository has a single job; [] names no skipped job", stagingSkippedJobs))
	}
	for index, job := range staging.SkippedJobs {
		if job == staging.SingleJob || job == staging.VerdictJob || slices.Contains(staging.SkippedJobs[:index], job) {
			problems.invalid(stagingSkippedJobs, fmt.Errorf("%s cannot repeat a job or name a verdict job", stagingSkippedJobs))
			break
		}
	}
	if staging.ExemptJob != "" && (staging.ExemptJob == staging.VerdictJob || staging.ExemptJob == staging.SingleJob) {
		problems.invalid(stagingExempt, fmt.Errorf("%s cannot name a verdict job", stagingExempt))
	}
	own := mergebot.OwnCIConfig{Workflow: workflow(ownCIWorkflow), Job: text(ownCIJob, enabled), BuildStep: text(ownCIBuildStep, enabled)}
	return staging, own
}
