package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const (
	stagingRefPrefix = "DISPATCH_MERGE_BOT_STAGING_REF_PREFIX"
	stagingWorkflow  = "DISPATCH_MERGE_BOT_STAGING_WORKFLOW"
	stagingVerdict   = "DISPATCH_MERGE_BOT_STAGING_VERDICT_JOB"
	stagingSingle    = "DISPATCH_MERGE_BOT_STAGING_SINGLE_JOB"
	stagingExempt    = "DISPATCH_MERGE_BOT_STAGING_EXEMPT_JOB"
	stagingRunGrace  = "DISPATCH_MERGE_BOT_STAGING_RUN_GRACE"
	stagingStall     = "DISPATCH_MERGE_BOT_STAGING_STALL_AFTER"
	ownCIRepos       = "DISPATCH_MERGE_BOT_OWN_CI_REPOS"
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
		{Name: "DISPATCH_MERGE_GROUP_CANCELS", Required: "no",
			Description: "Comma-separated `owner/name/workflow file` entries, such as `acme/widgets/ci.yaml`, naming the workflows whose merge-group runs the merge-group cancel acts on, with the cancel App of the `DISPATCH_CANCEL_APP_*` settings; empty turns the cancel off, and no cancel App client is built. Each repository is lowercased and checked as a `DISPATCH_MERGE_WINDOW_REPOS` entry is, each workflow is a file name ending `.yaml` or `.yml`, and a repeated entry is taken once. It is apart from the merge window: either runs without the other. Requires NATS, the three cancel App settings, and the primary GitHub App's key (the intake that records the events needs it); an invalid entry, DISPATCH_NATS_DISABLED=1 or a cancel App setting left unset refuses startup, and without the primary App's key the cancel stays off and its boot line says why."},
		{Name: "DISPATCH_MERGE_BOT_MODES", Default: "every repository's merge bot is off", Required: "no",
			Description: "Comma-separated `owner/name=<mode>` entries for DISPATCH_MERGE_WINDOW_REPOS. Repository names are trimmed, lowercased and unique. Modes are `off`, `print`, `stage`, `drain` and `land`. An omitted repository is off. Print records changed proposals, queue outcomes and run causes without GitHub writes. Stage also builds and pushes staging refs, whose push starts the configured workflow, and records their results. Land also merges each passed group itself, with no merge queue, one unit at a time in the group's order: after it reads that the default branch is where its last merge left it, the bot posts the merge-bot check's success on the unit's heads and at once squash-merges a pull request pinned to its tested head, or a GitHub stack through one asynchronous squash merge of its top layer pinned to that layer's tested head (only in a repository DISPATCH_MERGE_BOT_STACKS names); after the last merge the default branch's tree must be the tree the staging tested. Each head the bot posted success on and did not merge gets the check's failure, also after a restart. Drain is the handover out of land: the bot merges nothing new, waits for a stack merge GitHub is running and then ends the landing in flight, lets an in-flight staging run on to its verdict and land nothing, records no group, starts no staging, posts the check's failure on each head where it posted success and did not merge, and writes a `drained` row to the merge journal only after a read shows no such success standing. Move a repository from land to drain, and wait until no staging is in flight and the latest action in GET /api/v2/merge-bot/journal is `drained`, before moving it to off or print. Values take effect at startup. Invalid entries refuse startup and name this setting and the entry. A repository in stage, drain or land mode refuses startup where the GitHub App's private key is missing, naming the repository and its mode, since the merge window that runs the bot needs the key; off and print start without it, the merge window off."},
		{Name: "DISPATCH_MERGE_BOT_GROUP_SIZES", Required: "when a repository is in print, stage, drain or land mode",
			Description: "Comma-separated `owner/name=<N>` entries. Repository names are trimmed, lowercased, in DISPATCH_MERGE_WINDOW_REPOS and unique; N is a whole number from 1 through 2147483647, both included. Stage, drain and land require N at most 43, so a stack's unit, which takes a group to N plus half of N, stays within the staging worker's 64 members. Each print, stage, drain or land repository needs N. The bot takes ready pull requests in shared delivery-rank order: a plain one while the group then holds at most N, a GitHub stack's unit while it then holds at most N plus half of N, independent of GitHub's queue capacity or recorded outcomes. A blank setting is allowed only when every repository is off. Values take effect at startup. Any other entry refuses startup. A stage, drain or land size refusal names the setting and its allowed bound without echoing the value; other entry refusals name the setting and entry."},
		{Name: stagingRefPrefix, Required: "in stage, drain or land mode",
			Description: "Branch prefix for GitHub Actions staging refs, ending in `/`. Add `<prefix>**` to the staging workflow's `on.push.branches` and allow the prefix in the conflict worker's MERGE_WINDOW_STAGING_REF_PREFIXES. The workflow and prefix are a convention Dispatch does not validate at startup. The prefix must be separate from the build and shadow namespaces."},
		{Name: stagingWorkflow, Required: "in stage, drain or land mode",
			Description: "Filename of the staging workflow under `.github/workflows`, including its `.yml` or `.yaml` extension. The workflow must run on pushes to staging refs."},
		{Name: stagingVerdict, Required: "in stage, drain or land mode unless DISPATCH_MERGE_BOT_STAGING_SINGLE_JOB is set",
			Description: "Exact GitHub Actions display name of the job that reports the group verdict in a workflow with multiple jobs."},
		{Name: stagingSingle, Required: "in stage, drain or land mode unless DISPATCH_MERGE_BOT_STAGING_VERDICT_JOB is set",
			Description: "Exact GitHub Actions display name accepted when it is the only job in the staging run."},
		{Name: stagingExempt, Required: "no",
			Description: "Exact display name of a job exempt from ordinary job-level verdict and retry classification. The job must complete, the workflow must succeed for a green verdict, and explicit timeouts and failed work steps still count."},
		{Name: stagingRunGrace, Required: "in stage, drain or land mode",
			Description: "Positive duration to wait for the expected Actions run to appear after the worker pushes. Exceeding it counts as a missed start and can cause a new push."},
		{Name: stagingStall, Required: "in stage, drain or land mode",
			Description: "Positive duration allowed for the initial build and push, a subsequent push, or a verdict after Dispatch observes the run complete."},
		{Name: ownCIRepos, Required: "no",
			Description: "Comma-separated repositories from DISPATCH_MERGE_WINDOW_REPOS that use Legion's separate pull-request CI proof. It reads the newest ci.yaml pull_request run and its ci job. Every repository still uses its required head checks."},
		{Name: "DISPATCH_MERGE_BOT_STACKS", Default: "no repository's stack route is proven", Required: "no",
			Description: "Comma-separated `owner/name` entries, each trimmed, lowercased, one of DISPATCH_MERGE_WINDOW_REPOS and named once: the repositories whose stack route is proven, where, in a throwaway repository with the same rules, one asynchronous squash merge of a GitHub stack's top layer, made as land mode makes it, landed every layer of the stack as tested. Until a repository is named, land mode leaves every layer of a GitHub stack, its bottom layer included, out of its groups with the reason `stack_not_proven`, and takes the other pull requests as before; print and stage take stacks whatever this setting says. A blank setting names no repository. Values take effect at startup. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_MERGE_WINDOW_CI_GATE", Default: "no repository is gated", Required: "no",
			Description: "Comma-separated owner/name repositories, each one DISPATCH_MERGE_WINDOW_REPOS names, its name trimmed and compared without regard to case, and named once. In each, after every decision the merge window sets a pull request's `merge-window:held` label to match its verdict, also where another writer changed the label: held adds it, free and not judged remove it; a write GitHub refused, one that ended with no answer that tells whether it landed, or one a pass's 20-second label budget left over, is sent again by the next pass. It writes through the secrets broker's GITHUB_MERGE_WINDOW_LABEL profile, which a gated repository needs served at startup, and records each write (`GET /api/v2/merge-window/labels`). When a repository leaves the setting, Dispatch removes, through the same profile, the label of each open pull request whose last counted write (one GitHub took, or an add of unknown outcome) was its own add, and no other. Unset or blank gates no repository. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", Default: "no approval check: approval is a standing approving review in every repository", Required: "when DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID is set",
			Description: "Name of the approval check run. In a repository of DISPATCH_MERGE_WINDOW_REPOS whose rules require a check of this name, the merge window takes approval only from a run of it by the App DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID names, concluded `success` at the pull request's current head: an approving review, a run of the same name by another App or a run at an older head is none, and no approval carries across a merge of the base. In every other repository approval stays a standing approving review. A repository's cutover is the step at which its rules require the check, and nothing in Dispatch changes for it: the window reads the rules at each evaluation. Set with DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID or not at all; set alone, set to `merge-window`, the window's own check run, or set while DISPATCH_MERGE_WINDOW_REPOS names no repository, it refuses startup, naming the setting."},
		{Name: "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", Default: "no approval check: approval is a standing approving review in every repository", Required: "when DISPATCH_MERGE_WINDOW_APPROVAL_CHECK is set",
			Description: "The GitHub App id, a positive whole number no greater than 2147483647 (GraphQL's `Int`, which the window's read of the check filters by), whose run of the DISPATCH_MERGE_WINDOW_APPROVAL_CHECK check is approval in a repository whose rules require that check; a run of the same name by another App is none. A repository's cutover is the step at which its rules require the check, and nothing in Dispatch changes for it. Set with DISPATCH_MERGE_WINDOW_APPROVAL_CHECK or not at all; set alone, set to anything but such a number, or set while DISPATCH_MERGE_WINDOW_REPOS names no repository, it refuses startup, naming the setting."},
		{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
			Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	},
})

var stagingWorkflowName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*\.ya?ml$`)

func readStagingConfig(env settingValues, modes mergebot.Modes, problems *settingProblems) mergebot.StagingConfig {
	required := false
	for repo := range modes {
		required = required || modes.HeadChecksEnabled(repo)
	}
	text := func(name string, required bool, check func(string) error) string {
		value := strings.TrimSpace(env.get(name))
		if value == "" {
			if required {
				problems.add(name, "required", fmt.Errorf("%s is required in stage, drain or land mode", name))
			}
			return ""
		}
		if err := check(value); err != nil {
			problems.invalid(name, fmt.Errorf("%s: %w", name, err))
		}
		return value
	}
	duration := func(name string) time.Duration {
		var value time.Duration
		text(name, required, func(raw string) error {
			parsed, err := time.ParseDuration(raw)
			if err != nil || parsed <= 0 {
				return errors.New("expected a positive Go duration such as 5m")
			}
			value = parsed
			return nil
		})
		return value
	}
	config := mergebot.StagingConfig{
		RefPrefix: text(stagingRefPrefix, required, conflicts.CheckGitHubStagingRefPrefix),
		Workflow: text(stagingWorkflow, required, func(value string) error {
			if !stagingWorkflowName.MatchString(value) {
				return errors.New("expected a workflow filename ending in .yml or .yaml")
			}
			return nil
		}),
	}
	jobName := func(name string) string {
		return text(name, false, func(value string) error {
			if strings.ContainsFunc(value, unicode.IsControl) {
				return errors.New("a job name cannot contain control characters")
			}
			return nil
		})
	}
	config.VerdictJob, config.SingleJob, config.ExemptJob = jobName(stagingVerdict), jobName(stagingSingle), jobName(stagingExempt)
	if required && config.VerdictJob == "" && config.SingleJob == "" {
		err := fmt.Errorf("set %s or %s in stage, drain or land mode", stagingVerdict, stagingSingle)
		problems.group("required", err, stagingVerdict, stagingSingle)
	}
	if config.ExemptJob != "" && (config.ExemptJob == config.VerdictJob || config.ExemptJob == config.SingleJob) {
		problems.invalid(stagingExempt, fmt.Errorf("%s cannot be a verdict job", stagingExempt))
	}
	config.RunGrace, config.StallAfter = duration(stagingRunGrace), duration(stagingStall)
	return config
}
