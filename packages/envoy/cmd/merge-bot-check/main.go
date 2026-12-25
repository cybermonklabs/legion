package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

var requestTimeout = 2 * time.Minute

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	days, layers                                                         int
	attempt                                                              int
	members                                                              []causeMember
	staging                                                              bool
	githubTokenCommand                                                   string
	jobMinutesFile                                                       string
	mainRef                                                              string
	sourceManifest                                                       string

	buildRun, principal, objects                    string
	queryFile, cacheFirst, cacheSecond, cacheTarget string
	command                                         commandRunner
	cluster, project, namespace, queryRun           string
}

type result struct{ failures, unknown, summary []string }

func (r *result) fail(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *result) unread(format string, args ...any) {
	r.unknown = append(r.unknown, fmt.Sprintf(format, args...))
}

func (r *result) judged(check func()) bool {
	n := len(r.unknown)
	check()
	return len(r.unknown) == n
}

type subcommand struct {
	name        string
	description string
	newRecord   func() any
	collect     func(context.Context, *apiClient, options, any) error
	check       func(any, options) result
	failFirst   bool
}

func failingFirst(command subcommand) subcommand {
	command.failFirst = true
	return command
}

func newSubcommand[R any](name, description string, collect func(context.Context, *apiClient, options, *R) error, check func(*R, options) result) subcommand {
	return subcommand{
		name:        name,
		description: description,
		newRecord:   func() any { return new(R) },
		collect: func(ctx context.Context, c *apiClient, o options, data any) error {
			return collect(ctx, c, o, data.(*R))
		},
		check: func(data any, o options) result { return check(data.(*R), o) },
	}
}

const usage = "usage: merge-bot-check <staging|cause|github-stack|required-set|writer|goal|private-names|untouched|verdict-time|build-run|group-targets|failed-targets> [flags]"
const exitHelp = "Exit status: 0 PASS, 1 FAIL, 2 invalid arguments, 3 UNKNOWN (unreadable or empty evidence)."

var subcommands = []subcommand{
	newSubcommand("required-set", `Checks the cutover's required checks, bypass list, merge settings and absent merge queue in ruleset 12331919 and in the rules GitHub applies to main. Also checks main's classic branch protection and the jobs and triggers of ci.yaml on main.
When ci is the only pull-request job, the active ruleset must require ci from GitHub Actions (App 15368). It may also require private-names from that App or merge-bot from App 5341240. A recorded split workflow instead requires ci-ok and pr-title from App 15368 and merge-bot from App 5341240. Either layout may require Dispatch verification from App 5341305. Unlisted checks and checks with a wrong or missing App fail.
The ruleset must require one approving review with or without Dispatch verification, or zero approving reviews with Dispatch verification. With zero approving reviews, both the ruleset and the rules GitHub applies to main must require Dispatch verification from App 5341305.
The ruleset has no merge_queue rule, a strict_required_status_checks_policy of false, a required_linear_history rule, and a pull_request rule whose allowed_merge_methods is squash alone. The pull_request rule must set require_code_owner_review to true even when it requires zero approving reviews. A missing pull_request rule or an explicit false fails. A record without the policy, the merge methods, the review count or the code-owner review setting is UNKNOWN.
The bypass list passes only with exactly one entry, RepositoryRole 5 (actor_type RepositoryRole, actor_id 5) in bypass_mode always; an empty list or a second entry fails, as does any other actor type, id or mode (pull_request among them), and a null or missing list is UNKNOWN.
main's rules hold the same required checks; a required check from any other ruleset, a merge_queue rule or a workflows rule from any ruleset fails.
main's classic branch protection must require no status check; a 404 "Branch not protected" or a disabled protection is none, and any other answer but a 200 is UNKNOWN.
The pull-request workflow must trigger on pull_request and on pushes to automation/merge-bot/**, with branches: ['automation/merge-bot/**'] as the push trigger's whole filter: the merge bot judges the run of each group it pushes there, so a missing staging trigger fails, as does a push trigger for any other branch, tag or path. GitHub lists a skipped job in a run and the bot judges a staging run only when it lists ci alone, so ci is the one job; main-cache, ci-ok and any other job fail. ci waits for no job and runs on every staging push and every pull request that is not a draft, at each of its heads. Under the name ci, or with no name, it has no if, and its pull_request types include opened, synchronize and reopened (GitHub's default when types is left out). To skip a draft it must be main's job: the name ${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}, which GitHub evaluates only when the job runs, with if: github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft, and types that also include ready_for_review, since a draft marked ready with no new commit starts only a ready_for_review run. Any other if fails. GitHub reports a skipped job as a passing check, so the draft if under the name ci fails, and so does the draft name with any other if. A pull_request filter applies to the whole workflow, and ci must run for every pull request into main, so the trigger takes no branch or path filter: branches, branches-ignore, paths or paths-ignore fails with any value, an empty list included. The check does not read filter patterns. A pull_request trigger or types the check cannot read is UNKNOWN, as is any other key under the trigger. A recorded split workflow must have a merge_group trigger.
The checker resolves YAML aliases. A record with another file or ref, or text whose Git blob hash is not its sha, fails. A live read whose text and sha differ is UNKNOWN, as is an unreadable workflow.
Evidence: the GitHub ruleset, main's rules, main's classic branch protection and ci.yaml on main, live or recorded JSON.`,
		collectRequiredSet, checkRequiredSet),
	newSubcommand("staging", `Checks GitHub Actions evidence for a merge bot staging push of .github/workflows/ci.yaml at its expected SHA. This does not read the deployment's legion/full-suite status.
The run and its ci-ok job, or its sole ci job, must pass. The actor and triggering actor must be the bot user of App 5341240.
Each build, test or run invocation must name a remote cache and enable native cache writes. It must not disable cache reads or test result reuse.
Evidence: GitHub's run, jobs and attempt number, and the canonical cache options for each Bazel invocation. For a one-job run, the check reads the complete invocation from root bep.json in bazel-bep. For a split run, it reads ordinary/bep.json or the empty-part marker in each leg's artifact.`,
		collectStaging, checkStaging),
	newSubcommand("cause", `Replays a completed staging run's cause for the given pull requests at their tested heads. It prints the failed targets left out using recorded base attempts, the members that reach other failures, and the cause verdict. It reads GitHub and Dispatch without starting a run.`, collectCause, checkCause),
	newSubcommand("github-stack", "Checks that the bot lands a group of one plain pull request and a native GitHub stack, as three identities: an agent profile's token of an App other than App 5341240 opens every pull request, App 5341240 approves each at its tested head through its GITHUB_LEGION_REVIEWER profile, and App 5341240 then, after a read of main, posts merge-bot on the plain pull request's head and squash-merges it at that head, and posts merge-bot on every layer's head and makes one merge-async call on the top layer with merge_method squash and sha at its tested head. It passes when main took the plain pull request's squash commit, then one squash commit per layer in stack order, each with one parent and the first on the tested main, every pull request was opened by another login than App 5341240's and reads merged by that App with its approval at its merged head from before its merge call, GitHub closed the stack, and main's tree is the staging tree, and when GitHub refuses each negative case, each on its own two-layer stack: a call with no merge_method (or one that leaves no merge commit), a lower layer without merge-bot, and a top head moved after its test, refused by the pinned sha.\nRules: main's rules must be the route's: linear history, squash as the one merge method, no merge_queue rule, no requirement that branches be up to date, merge-bot required from App 5341240, and exactly one approving review with a code owner's review (required_approving_review_count 1, require_code_owner_review true), as ruleset 12331919 holds, with no CODEOWNERS line that owns the run's files; anything else refuses the run before its first write.\nFaults: --no-merge-method, --lower-unposted, --moved-layer or --wrong-staging plants one fault in a live run's group, alone, and opens no negative case: the group's call names no merge_method, the lowest layer gets no merge-bot, the top layer's head moves after its test and before the call (GitHub's 400 or 409 for that stale sha refuses the call), or the staging holds a file no pull request holds. The check must then fail; a record that names a fault it does not show is UNKNOWN.\nTokens: GH_AUTHOR_TOKEN holds the agent profile's token, GH_REVIEWER_TOKEN App 5341240's reviewer-profile token, and GH_TOKEN App 5341240's installation token; the run refuses before any write when one is empty, and no flag takes them. Before any write, GH_TOKEN must read current_user_can_bypass never on each ruleset that applies main's linear history, pull_request or required-check rule; any other value, or none, is UNKNOWN, since a token that may bypass a ruleset merges past its rules.\nEvidence: the repository's name as GitHub answers it, the rules GitHub applies to main, current_user_can_bypass on each of their rulesets as GH_TOKEN reads it, the read of CODEOWNERS at main's head, the App's login from its own check run, each pull request's author, each layer's stack object, the staging commit, each approval, every read of main and every post, the merge answers and results, each pull request's merge with its commit's parents, the stack's open, main's head and tree at the end, and every write the run sent.\nWrites to the scratch repository.",
		collectGithubStack, checkGithubStack),
	newSubcommand("writer", "Checks that App 5341240's bot user, legion-implementer[bot], made every merge of the day into main, as the merge bot's journal records it.\nA commit lands on main when the update of main that brought it happened, as main's activity log records it (a force push brings the commits above the merge base of its before and after, from GitHub's compare); never by its committer date or its pull request's merged_at, which GitHub stamps up to a second later. Each commit on main's first-parent history that landed on the day is the squash commit of a layer of one row of the day's journal, which lists each row the bot wrote, posted or confirmed on the day, each row a layer of which landed on it, and each unit row open at its start. It is merged by legion-implementer[bot] at the head its group tested; a row's first layer is one commit on the commit the row read on main, which main held at the row's write, and each later layer one commit on the layer below; the next row read the commit the last merge made, unless the journal shows a stop (a row that confirmed no merge, or a drain) between them. A row's merged layers are a run from its lowest layer: a confirmed row's, and the run of a row whose failure the bot posted or whose merge GitHub refused, which count as the bot's merges unless its refused_kind says the merge was outside its landing. The newest merge-bot check run of App 5341240 posted at each merged head before its merge is a success posted no earlier than the row's write, and it still stands. At the day's end no merge-bot run of App 5341240 that GitHub lets through (success, neutral, skipped) stands on an open pull request's head, or a head the journal names, that the bot was not merging; the bot stops merging a head when it records its refusal (refused_at) or its failure post (failure_posted_at). A merge or a standing success that only a journal row not yet settled explains, one on a row whose give-up time the journal does not hold and whose success was replaced after midnight, or a refusal with no refused_kind or an unknown one, is UNKNOWN. The ruleset's bypass list passes required-set's rule: exactly one entry, RepositoryRole 5 in mode always. The report lists each merge found done with its head, its parent and the time from its success to the merge.\nEvidence: the day's journal; --main-ref's first-parent history in the checkout, fetched past the day's end, with GitHub's main after it and, where they differ, GitHub's compare of the two; down that history, each commit's merged pull request with its merged_by, main's activity log and GitHub's compare of each force push in it, to the first commit that landed before the day and every row's write, or to the first the log read to its end cannot date; every open pull request; the merge-bot check runs of App 5341240 at each judged head; and ruleset 12331919, read last.",
		collectWriter, checkWriter),
	failingFirst(
		newSubcommand("goal", "Checks R10 over the days from the cutover: the top-ranked 10% of ready pull requests wait at most 2 hours at the median and 4 hours at each hourly reading, merges a day hold their floor, no more are ready and not merged at the end than at the start, under 20% of group runs are cancelled, and no commit the bot merged adds a failed test.\nEvidence: main's first-parent history, GitHub's pull requests and group runs, and Dispatch's recorded groups, staging runs and merge journal. For a failed sole ci job, read bazel-bep and report any named tests. For a split run, read each failed leg's artifact and compare to the main record at the last merge. Use --job-minutes-file for both weeks' runner job-minutes. These minutes do not affect the verdict.",
			collectGoal, checkGoal)),
	failingFirst(
		newSubcommand("private-names", "Checks whether private-names caused incorrect omissions from the day's recorded groups.\nEvidence: Dispatch groups, GitHub base-change and force-push timelines and check runs at each omitted head. An unchanged omission is also judged at the next recorded group; unrecorded passes are not judged.",
			collectPrivateNames, checkPrivateNames)),
	newSubcommand("untouched", "Checks recorded ci-ok evidence from a merge group or staging push: every failed job must be a test leg whose failed-target file explains it, and the group's change must reach none of its failed targets (mergebot.FindCause).\nEvidence: the run's attempt-1 jobs and steps, leaving out ci-ok's own job, the run's artifacts, each failed leg's failed-target file and the group's change, git diff from the comparison base to the tested commit.",
		collectUntouched, checkUntouched),
	newSubcommand("verdict-time", "Checks that Dispatch decides each event that can change a verdict within 30s at the 95th percentile: every event, read from its own source, has a decided row in the merge window's journal; a Dispatch row carries Dispatch's time, not GitHub's; while the CI gate writes labels, each changed verdict that the held label does not match gets Dispatch's label write.\nEvidence: an independent source manifest for the full UTC day; the journal (GET /api/v2/merge-window/decisions) and the day's label writes; GitHub's repository activity, each pull request's issue events, reviews, and the runs at its heads of the checks main's rulesets required then; Dispatch's event log, plan and acceptance writes, design-gate changes, stagings by start and by end day, and all pull requests credited to the issues named by those sources.",
		collectVerdictTime, checkVerdictTime),
	newSubcommand("build-run", "Checks one build-service run of a staging that the bot landed, named by --run <staging id>/<push n>.\nWho made the Jobs: for each Job of the run, a create row (io.k8s.batch.v1.jobs.create in --namespace) in the Cloud Audit Logs of --cluster in --project, read with gcloud logging read, shows --principal creating it with the UID that the journal holds. A create row of another UID or principal fails; no row for a Job is UNKNOWN.\nWhat they tested: each part's BEP names the staging commit (build metadata COMMIT_SHA) and the staging's base (--repo_env=LEGION_BASE_SHA), and each base file that the part staged (part.json's base_files) has the SHA-256 of that file at the base commit in the checkout (git cat-file).\nCoverage: the parts together test each test and build each other target of --query-file, the output of bazel query --output=streamed_jsonproto over //... at the staging commit, run in a Job of its own, with --query-run, that Job's record of the commit it queried, its exit and the rules it listed. A --test_size_filters option in a part's Bazel command fails. Without the file the arm is UNKNOWN.\nThe cache: --cache-first and --cache-second are the BEPs of two runs of a planted commit, and --cache-target is its fresh test. The first run has remote uploads on and executes the test; the second takes it from the shared cache and does not execute it. Without them the arm is UNKNOWN.\nThe run of main: the staging's main_runs hold a full run of the commit that the group's last merge made, as the merge journal records it, with an accepted outcome. Dispatch's principal created its Jobs, its parts cover the same list (the landed tree must be the staging's tree), and its outcome is the one its parts' Bazel exits give.\nThe journal: an outcome of passed or failed needs every Job to end complete and the parts' Bazel exits (group.exit) to give it. No GitHub Actions run ran on the run's ref under automation/merge-bot-build/.\nEvidence: Dispatch's staging (GET /api/v2/merge-bot/staging: tester, pushes[].build, main_runs) and merge journal; the audit rows; each complete part Job's group.exit, part.json and bep.json at their recorded generations under --objects, read with gcloud storage cat; git in the checkout; GitHub's workflow runs on the ref. Jobs, objects or audit rows that cannot be read are UNKNOWN.",
		collectBuildRun, checkBuildRun),
	newSubcommand("group-targets", "Checks the per-target reports of one build-service run, named by --build-run <staging id>/<push n>, against its parts' BEPs and test.xml files.\nEach test target of --query-file (bazel query --output=streamed_jsonproto over //... at the staging commit, run in a Job of its own, with --query-run) has a report at the staging commit for each member at the head that the staging holds. A target that ran or came from the cache reports the BEP's result and cache flag and the test cases of its test.xml (its cached test.xml for a cached target). A target that a failure kept from running reports no result and no case and names the BEP's failure. A target with a missing output (no BEP result or no test.xml) reports no result, so it proves no check. Its external field follows the target's tags. The reports belong to the run that Dispatch accepted, and the selection report's reached set equals the list.\nEvidence: Dispatch's staging (GET /api/v2/merge-bot/staging), each complete part Job's bep.json and testlogs/<package>/<name>/test.xml at their recorded generations under --objects (gcloud storage cat), and the batches of reports at the staging commit (GET /api/v2/merge-bot/target-reports?repo=&commit=). A BEP or report that cannot be read is UNKNOWN.",
		collectGroupTargets, checkGroupTargets),
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	if args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(stderr, usage+"\n\nSubcommands:")
		for _, command := range subcommands {
			description, _, _ := strings.Cut(command.description, "\n")
			_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", command.name, description)
		}
		_, _ = fmt.Fprintf(stderr, "  %-14s %s\n", "failed-targets", failedTargetsSummary)
		_, _ = fmt.Fprintln(stderr, "\n"+exitHelp)
		return 0
	}
	if args[0] == "failed-targets" {
		return runFailedTargets(args[1:], stdout, stderr)
	}
	i := slices.IndexFunc(subcommands, func(command subcommand) bool { return command.name == args[0] })
	if i < 0 {
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q\n", args[0])
		return 2
	}
	command := &subcommands[i]
	fs := flag.NewFlagSet(command.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "usage: merge-bot-check %s [flags]\n\n%s\n\n%s\n\nFlags:\n", command.name, command.description, exitHelp)
		fs.PrintDefaults()
	}
	var o options
	var members string
	fs.StringVar(&o.repo, "repo", "cybermonklabs/legion", "GitHub owner/repository")
	fs.StringVar(&o.fromFile, "from-file", "", "read recorded JSON instead of live APIs")
	fs.StringVar(&o.record, "record", "", "write the input JSON, including inputs that fail")
	fs.StringVar(&o.githubAPI, "github-api", "https://api.github.com", "GitHub REST API base URL")
	switch command.name {
	case "staging":
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
	case "cause":
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.IntVar(&o.attempt, "attempt", 1, "exact attempt to replay")
		fs.StringVar(&members, "members", "", "staging pull requests as number@full-commit-SHA, separated by commas")
	case "github-stack":
		fs.IntVar(&o.layers, "layers", 3, "number of stack layers, 2 through 30")
		for _, fault := range stackFaults {
			fs.BoolFunc(fault, "plant the fault "+fault+" in a live run's group, alone; the check must then fail", func(string) error {
				if o.fault != "" && o.fault != fault {
					return fmt.Errorf("a run plants one fault at most, and --%s is set", o.fault)
				}
				o.fault = fault
				return nil
			})
		}
	case "writer":
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
		fs.StringVar(&o.mainRef, "main-ref", "origin/main", "git ref of main in the checkout, fetched after the day's end")
	case "verdict-time":
		fs.StringVar(&o.sourceManifest, "source-manifest", "", "JSON file with repo, day and every independently captured source event for that UTC day; required for a live verdict")
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	case "private-names":
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	case "goal":
		fs.StringVar(&o.from, "from", "", "the cutover's time, RFC 3339 (2026-12-09T05:00:00Z); the window starts there")
		fs.IntVar(&o.days, "days", 7, "number of days")
		fs.StringVar(&o.githubTokenCommand, "github-token-command", "", "a shell command that prints a GitHub token, run in place of GH_TOKEN for the first token, again 50 minutes after each token it gave, after a wait for a rate-limit reset and on a 401; what it prints is never shown or recorded")
		fs.StringVar(&o.jobMinutesFile, "job-minutes-file", "", "the file job-minutes.sh writes for the same --from and --days: each week's runner job-minutes, recorded with the rest; without it they are UNKNOWN")
		fs.StringVar(&o.mainRef, "main-ref", "origin/main", "the ref of main, in the checkout goal runs in (BUILD_WORKSPACE_DIRECTORY under bazel run), whose first-parent history counts the merges into main; fetch it first; a ref that starts with '-' is refused")
	case "untouched":
		fs.Int64Var(&o.run, "run", 0, "the merge-group or staging workflow run id")
		fs.Int64Var(&o.self, "self", 0, "ci-ok's own check run id (job.check_run_id), left out of the run's jobs")
		fs.StringVar(&o.base, "base", "", "the comparison base the run's targets job wrote to base.txt")
		fs.StringVar(&o.head, "head", "HEAD", "the tested commit")
		fs.BoolVar(&o.staging, "staging", false, "the run is the merge bot's staging push, whose verdict is ci-ok")
	case "build-run", "group-targets":
		runFlag := map[string]string{"build-run": "run", "group-targets": "build-run"}[command.name]
		fs.StringVar(&o.buildRun, runFlag, "", "the build-service run: <staging id>/<push n>, the staging's UUIDv7 and its push number")
		fs.StringVar(&o.objects, "objects", "", "the gs:// prefix that holds each Job's objects as <prefix><job name>/<object>, as the deployment configures it")
		fs.StringVar(&o.queryFile, "query-file", "", "the output of bazel query --output=streamed_jsonproto over //... at the staging commit, run in a Job of its own; without it the list's arms are UNKNOWN")
		fs.StringVar(&o.queryRun, "query-run", "", `that query Job's record, {"commit": <the commit it queried>, "exit": <bazel query's exit>, "targets": <the rules it listed>}; without it the list's arms are UNKNOWN`)
		if command.name == "build-run" {
			fs.StringVar(&o.principal, "principal", "", "Dispatch's Google identity, whose audit create rows count as Dispatch's")
			fs.StringVar(&o.cacheFirst, "cache-first", "", "bep.json of the first run of the planted commit")
			fs.StringVar(&o.cacheSecond, "cache-second", "", "bep.json of the second run of the planted commit, from a fresh output base")
			fs.StringVar(&o.cacheTarget, "cache-target", "", "the planted commit's fresh test target")
			fs.StringVar(&o.cluster, "cluster", "", "the GKE cluster that runs the build Jobs, whose Cloud Audit Logs hold their create rows")
			fs.StringVar(&o.project, "project", "", "the GCP project of --cluster")
			fs.StringVar(&o.namespace, "namespace", "", "the Kubernetes namespace of the build Jobs")
		}
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if !repoName.MatchString(o.repo) {
		_, _ = fmt.Fprintln(stderr, "--repo must name owner/repository")
		return 2
	}
	if command.name == "goal" && o.days < 1 {
		_, _ = fmt.Fprintln(stderr, "--days must be positive")
		return 2
	}
	if command.name == "github-stack" && (o.layers < 2 || o.layers > 30) {
		_, _ = fmt.Fprintln(stderr, "--layers must be from 2 through 30: a stack has two layers or more, and the merge window walks at most 30 (mergewindow.maxChain)")
		return 2
	}
	if o.fault != "" && o.fromFile != "" {
		_, _ = fmt.Fprintln(stderr, "a fault applies to a live run, not to --from-file: the record names its own fault")
		return 2
	}
	if o.sourceManifest != "" && o.fromFile != "" {
		_, _ = fmt.Fprintln(stderr, "--source-manifest applies to a live run, not to --from-file: the record contains its own source manifest")
		return 2
	}
	if o.fromFile == "" {
		if command.name == "cause" {
			if o.run <= 0 || o.attempt <= 0 {
				_, _ = fmt.Fprintln(stderr, "cause requires --run and a positive --attempt")
				return 2
			}
			var err error
			o.members, err = parseCauseMembers(members)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, err)
				return 2
			}
		}
		if err := buildRunArguments(command.name, o); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		if (command.name == "staging" || command.name == "untouched") && o.run <= 0 {
			_, _ = fmt.Fprintln(stderr, "--run is required")
			return 2
		}
		if command.name == "untouched" && (o.self <= 0 || o.base == "") {
			_, _ = fmt.Fprintln(stderr, "untouched requires --self and --base")
			return 2
		}
		dateFlag, date := "", ""
		switch command.name {
		case "writer", "private-names", "verdict-time":
			dateFlag, date = "day", o.day
		}
		if _, err := time.Parse(time.DateOnly, date); dateFlag != "" && err != nil {
			_, _ = fmt.Fprintf(stderr, "--%s must be YYYY-MM-DD\n", dateFlag)
			return 2
		}
		repoNamed := false
		fs.Visit(func(f *flag.Flag) { repoNamed = repoNamed || f.Name == "repo" })
		if command.name == "github-stack" && (strings.EqualFold(o.repo, productionRepo) || !repoNamed) {
			_, _ = fmt.Fprintln(stderr, "github-stack requires --repo naming a scratch repository, not cybermonklabs/legion")
			return 2
		}
		if _, err := time.Parse(time.RFC3339, o.from); command.name == "goal" && err != nil {
			_, _ = fmt.Fprintln(stderr, "--from must be the cutover's time, RFC 3339 (2026-12-09T05:00:00Z)")
			return 2
		}
		if fs.Lookup("main-ref") != nil && (o.mainRef == "" || strings.HasPrefix(o.mainRef, "-")) {
			_, _ = fmt.Fprintln(stderr, "--main-ref must name a git ref")
			return 2
		}
	}
	data := command.newRecord()
	var collection struct {
		ReadError string `json:"read_error,omitempty"`
	}
	if o.fromFile != "" {
		b, err := os.ReadFile(o.fromFile)
		if err == nil {
			err = json.Unmarshal(b, data)
			if err == nil {
				err = json.Unmarshal(b, &collection)
			}
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot read recorded input: %v\n", err)
			return 3
		}
	} else {
		client := &apiClient{http: &http.Client{Timeout: requestTimeout}, github: strings.TrimRight(o.githubAPI, "/"), githubToken: os.Getenv("GH_TOKEN"), dispatch: strings.TrimRight(os.Getenv("DISPATCH_URL"), "/"), dispatchToken: os.Getenv("DISPATCH_TOKEN")}
		if err := command.collect(ctx, client, o, data); err != nil {
			collection.ReadError = err.Error()
		}
	}
	if o.record != "" {
		b, err := json.MarshalIndent(data, "", "  ")
		if err == nil && collection.ReadError != "" {
			var fields map[string]json.RawMessage
			err = json.Unmarshal(b, &fields)
			if err == nil {
				fields["read_error"], err = json.Marshal(collection.ReadError)
			}
			if err == nil {
				b, err = json.MarshalIndent(fields, "", "  ")
			}
		}
		if err == nil {
			err = os.WriteFile(o.record, append(b, '\n'), 0600)
		}
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "UNKNOWN: cannot write recording: %v\n", err)
			return 3
		}
	}
	if collection.ReadError != "" {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+collection.ReadError)
		return 3
	}
	r := command.check(data, o)
	for _, summary := range r.summary {
		_, _ = fmt.Fprintln(stdout, summary)
	}
	for _, failure := range r.failures {
		_, _ = fmt.Fprintln(stderr, "FAIL: "+failure)
	}
	for _, unknown := range r.unknown {
		_, _ = fmt.Fprintln(stderr, "UNKNOWN: "+unknown)
	}
	if command.failFirst && len(r.failures) > 0 {
		return 1
	}
	if len(r.unknown) > 0 {
		return 3
	}
	if len(r.failures) > 0 {
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "PASS: "+command.name)
	return 0
}
